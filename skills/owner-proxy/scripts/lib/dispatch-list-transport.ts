import { fileURLToPath } from "node:url";
import { captureCommand, dispatchApiAnswer } from "./commands.ts";
import { requireDispatchReadAnswer, UnreadableJudgeFact } from "./judge-read-failures.ts";
import { asObject, stringField } from "./json.ts";
import { isolatedReportOrigin } from "./report-destination.ts";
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

export interface CliDispatchListOptions
  extends Omit<Parameters<typeof captureCommand>[1], "stdin"> {
  command?: readonly string[];
}

export function cliDispatchListGet({
  command = ["dispatch", "api"],
  ...options
}: CliDispatchListOptions): DispatchListGet {
  return async (path, asOf) => {
    const embedded = URL.parse(path, "https://dispatch.invalid")?.searchParams.get("as_of");
    const historical = asOf ?? embedded;
    if (historical != null) throw new DispatchHistoricalCliReadError(path, historical);
    const result = await captureCommand([...command, "--path", path], options);
    if (result.timedOut) throw new Error(`Dispatch read timed out: ${path}`);
    const answer = dispatchApiAnswer(result.code, result.stdout, result.stderr);
    return { body: requireDispatchReadAnswer(path, answer), headers: new Headers() };
  };
}

export interface BrokerDispatchListOptions
  extends Omit<Parameters<typeof captureCommand>[1], "stdin"> {
  origin: string;
  secret: string;
  expectedOwner: string;
  grantTtlMs: number;
  reason: string;
}

const workerPath = fileURLToPath(import.meta.url);
const identityPath = "/auth/whoami";

export function dispatchBrokerOrigin(input: string, env: NodeJS.ProcessEnv): string {
  const origin = URL.parse(input);
  if (
    !origin ||
    origin.username ||
    origin.password ||
    origin.pathname !== "/" ||
    origin.search ||
    origin.hash ||
    (origin.protocol !== "https:" &&
      isolatedReportOrigin({ ...env, DISPATCH_URL: input }) !== origin.origin)
  )
    throw new Error("Dispatch broker reads require an HTTPS origin or attested loopback");
  return origin.origin;
}

function sameCut(left: string | null | undefined, right: string | null | undefined): boolean {
  const expected = timestampMicros(left);
  return expected !== undefined && expected === timestampMicros(right);
}

function listRequest(origin: string, path: string, asOf?: string) {
  const url = URL.parse(path, origin);
  if (
    !/^\/(?![/\\])/.test(path) ||
    url?.origin !== origin ||
    url.username ||
    url.password ||
    url.hash
  )
    throw new Error("Dispatch broker reads require a same-origin relative Dispatch route");
  const [embedded, duplicate] = url.searchParams.getAll("as_of");
  const cut = asOf ?? embedded;
  if (
    duplicate !== undefined ||
    (cut !== undefined && timestampMicros(cut) === undefined) ||
    (asOf !== undefined && embedded !== undefined && !sameCut(asOf, embedded))
  )
    throw new Error("Dispatch broker reads require one valid historical cutoff");
  if (asOf !== undefined && embedded === undefined) url.searchParams.set("as_of", asOf);
  return { url, cut };
}

export function brokerDispatchListGet({
  origin: configuredOrigin,
  secret,
  expectedOwner,
  grantTtlMs,
  reason,
  ...options
}: BrokerDispatchListOptions): DispatchListGet {
  return async (path, asOf) => {
    const env = { ...(options.env ?? process.env) };
    delete env.DISPATCH_TOKEN;
    const origin = dispatchBrokerOrigin(configuredOrigin, env);
    const { cut } = listRequest(origin, path, asOf);
    const result = await captureCommand(
      [
        "agent-secrets",
        `${secret}=DISPATCH_TOKEN`,
        "--reason",
        reason,
        "--ttl",
        `${grantTtlMs / 1_000}s`,
        "--wait",
        "0s",
        "--",
        process.execPath,
        workerPath,
        origin,
        expectedOwner,
        path,
        ...(asOf === undefined ? [] : [asOf]),
      ],
      { ...options, env }
    );
    if (result.timedOut) throw new Error(`Dispatch broker read timed out: ${path}`);
    if (result.code !== 0) throw new Error(`Dispatch broker request failed (exit ${result.code})`);
    let response: Record<string, unknown> | null;
    try {
      response = asObject(JSON.parse(result.stdout));
    } catch {
      throw new Error("Dispatch broker worker returned an invalid response");
    }
    if (response?.kind === "different_owner")
      throw new UnreadableJudgeFact(
        "Dispatch broker credential did not identify the expected owner"
      );
    if (response?.kind === "http" && typeof response.status === "number") {
      requireDispatchReadAnswer(response.identity === true ? identityPath : path, {
        status: response.status,
        body: null,
      });
    }
    if (response?.kind !== "json" || !Object.hasOwn(response, "body"))
      throw new Error("Dispatch broker worker returned an invalid response");
    const headers = new Headers();
    if (typeof response.cut === "string") headers.set("Dispatch-As-Of", response.cut);
    if (typeof response.absent === "string") headers.set("Dispatch-As-Of-Absent", response.absent);
    if (cut !== undefined && !sameCut(cut, headers.get("Dispatch-As-Of")))
      throw new UnreadableJudgeFact("Dispatch did not attest the requested historical cutoff");
    return { body: response.body, headers };
  };
}

async function readBrokerList(origin: string, owner: string, path: string, asOf?: string) {
  const base = dispatchBrokerOrigin(origin, process.env);
  const { url } = listRequest(base, path, asOf);
  const token = process.env.DISPATCH_TOKEN?.trim();
  if (!token) throw new Error("Dispatch broker worker received no credential");
  const get = (target: URL) =>
    fetch(target, {
      headers: { Authorization: `Bearer ${token}`, Accept: "application/json" },
      redirect: "error",
    });
  const identity = await get(new URL(identityPath, base));
  if (!identity.ok) return { kind: "http", identity: true, status: identity.status };
  const login = parseDispatchCredentialLogin(await identity.json());
  if (login !== owner.trim().toLowerCase())
    return { kind: "different_owner" };
  const response = await get(url);
  if (!response.ok) return { kind: "http", status: response.status };
  return {
    kind: "json",
    body: await response.json(),
    cut: response.headers.get("Dispatch-As-Of"),
    absent: response.headers.get("Dispatch-As-Of-Absent"),
  };
}

export function parseDispatchCredentialLogin(person: unknown): string | undefined {
  if (stringField(person, "kind") !== "user") return;
  return stringField(person, "login").trim().toLowerCase() || undefined;
}

if (import.meta.main) {
  try {
    const [, , origin, owner, path, asOf] = process.argv;
    if (!origin || !owner || !path)
      throw new Error("Dispatch broker worker requires a read target");
    process.stdout.write(`${JSON.stringify(await readBrokerList(origin, owner, path, asOf))}\n`);
  } catch {
    process.exitCode = 1;
  }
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
    if (asOf !== undefined && !sameCut(asOf, headers.get("Dispatch-As-Of")))
      throw new Error("Dispatch did not attest the requested historical cutoff");
    return { value: decode(body, headers), headers };
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    throw new DispatchListReadError(path, scope, asOf, error);
  }
}
