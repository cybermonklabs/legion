import { lstat, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  dispatchKeyCredentialFingerprint,
  dispatchKeyCredentialPath,
  dispatchOwnSessionEnv,
  isolatedReportOrigin,
  requireDispatchKeySession,
} from "./dispatch-key-credential.ts";
import {
  captureCommand,
  DispatchDestinationRefused,
  finalDispatchCommentDestination,
  type KeyedCaptureOptions,
  legacyDispatchCommentDestination,
} from "./dispatch-keyed-command.ts";
import { asObject, stringField } from "./json.ts";

export interface DispatchKeyedPostRequest {
  path: string;
  key: string;
  body: Record<string, unknown> | string;
  login?: string;
  beforeSpawn?(): Promise<void>;
}

export interface DispatchKeyedPostAnswer {
  status: number;
  code?: string;
  body: unknown;
  headers?: { "idempotency-replayed"?: string };
}

export type DispatchKeyedPostOutcome =
  | (DispatchKeyedPostAnswer & { kind: "receipt"; receipt: Record<string, unknown> })
  | (DispatchKeyedPostAnswer & { kind: "refused"; code: string })
  | (DispatchKeyedPostAnswer & {
      kind: "route_ended";
      status: 410;
      code: "API_V1_ENDED" | "API_ROUTE_ENDED";
    })
  | (DispatchKeyedPostAnswer & { kind: "in_flight"; status: 409; code: "KEY_IN_FLIGHT" })
  | (DispatchKeyedPostAnswer & {
      kind: "committed_no_receipt";
      code: "KEY_COMMITTED" | "ANSWER_NOT_KEPT";
    })
  | (DispatchKeyedPostAnswer & { kind: "key_held"; status: 422; code: "KEY_REUSED" })
  | (Partial<DispatchKeyedPostAnswer> & { kind: "unknown" });

export function classifyDispatchKeyedPost(
  answer: DispatchKeyedPostAnswer | undefined
): DispatchKeyedPostOutcome {
  if (!answer) return { kind: "unknown" };
  const { status, code, body } = answer;
  const success = status >= 200 && status < 300;
  switch (code) {
    case "API_V1_ENDED":
    case "API_ROUTE_ENDED":
      if (status === 410) return { ...answer, status, code, kind: "route_ended" };
      break;
    case "KEY_IN_FLIGHT":
      if (status === 409) return { ...answer, status, code, kind: "in_flight" };
      break;
    case "KEY_COMMITTED":
      if (status === 409) return { ...answer, status, code, kind: "committed_no_receipt" };
      break;
    case "ANSWER_NOT_KEPT":
      if (success) return { ...answer, status, code, kind: "committed_no_receipt" };
      break;
    case "KEY_REUSED":
      if (status === 422) return { ...answer, status, code, kind: "key_held" };
      break;
    default:
      if (success && !code) {
        const receipt = asObject(body);
        if (receipt) return { ...answer, kind: "receipt", receipt };
      }
      if (
        status >= 400 &&
        status < 500 &&
        status !== 401 &&
        status !== 408 &&
        status !== 429 &&
        code &&
        /^[A-Z][A-Z0-9_]+$/.test(code) &&
        !code.startsWith("PROXY_")
      )
        return { ...answer, code, kind: "refused" };
  }
  return { ...answer, kind: "unknown" };
}

export type DispatchKeyedPost = (
  request: DispatchKeyedPostRequest
) => Promise<DispatchKeyedPostAnswer>;

export interface ProxyDispatchKeyedPostOptions extends Omit<KeyedCaptureOptions, "stdin"> {
  legacyPaths?: readonly string[];
}

const workerPath = fileURLToPath(import.meta.url);
const localOrigin = "http://dispatch";
const idempotencyKey = /^[A-Za-z0-9._:-]{1,128}$/;

function parseJson(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

export function validateDispatchIdempotencyKey(key: string): void {
  if (!idempotencyKey.test(key) || key.trim() !== key)
    throw new Error("Invalid Dispatch Idempotency-Key");
}

function validatePost(path: string, key: string, body: string, allowLegacy: boolean) {
  validateDispatchIdempotencyKey(key);
  if (!asObject(parseJson(body))) throw new Error("Dispatch keyed POST requires a JSON object");
  const target = URL.parse(path, localOrigin);
  if (
    target?.href === `${localOrigin}${path}` &&
    !target.hash &&
    (finalDispatchCommentDestination(path, body) ||
      (allowLegacy && legacyDispatchCommentDestination(path)))
  )
    return target;
  throw new Error("Unsupported Dispatch keyed POST route or destination");
}

export function decodeDispatchKeyedPostAnswer(text: string): DispatchKeyedPostAnswer | undefined {
  const response = asObject(parseJson(text));
  const status = response?.status;
  if (
    !response ||
    typeof status !== "number" ||
    !Number.isInteger(status) ||
    status < 100 ||
    status > 599 ||
    !Object.hasOwn(response, "body")
  )
    return;
  const code = stringField(response, "code");
  const replayed = stringField(response.headers, "idempotency-replayed");
  return {
    status,
    ...(code && { code }),
    body: response.body,
    ...(replayed && { headers: { "idempotency-replayed": replayed } }),
  };
}

async function runProxy(
  options: KeyedCaptureOptions,
  args: ["login"] | [mode: "post", path: string, key: string, login: string],
  legacyPath?: string
) {
  options.runtime.checkDeadline();
  const timeout = Math.ceil(Math.min(options.timeoutMs, options.runtime.remainingMs()));
  if (!Number.isSafeInteger(timeout) || timeout <= 0)
    throw new Error("Invalid Dispatch keyed proxy timeout");
  const directory = await mkdtemp(join(tmpdir(), "op-post-"));
  try {
    const socket = join(directory, "dispatch.sock");
    if (Buffer.byteLength(socket) > 107)
      throw new Error("Dispatch proxy socket path exceeds 107 bytes");
    const env = dispatchOwnSessionEnv(options.env);
    env.OWNER_PROXY_KEYED_POST_LEGACY_PATH = legacyPath;
    const result = await captureCommand(
      [
        "dispatch",
        "proxy",
        "--socket",
        socket,
        "--",
        process.execPath,
        workerPath,
        socket,
        String(timeout),
        ...args,
      ],
      { ...options, env, timeoutMs: timeout }
    );
    if (result.dispatchRefusal) throw new DispatchDestinationRefused(result.dispatchRefusal);
    if (result.timedOut) throw new Error("Dispatch keyed proxy timed out without an HTTP reply");
    return result;
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

export async function readDispatchProxyLogin({
  beforeSpawn: _beforeSpawn,
  ...options
}: ProxyDispatchKeyedPostOptions): Promise<string> {
  const result = await runProxy(options, ["login"]);
  const login = parseJson(result.stdout);
  if (result.code !== 0 || typeof login !== "string" || !login)
    throw new Error("Dispatch proxy did not attest its credential");
  return login;
}

export async function verifyDispatchProxySession(
  options: ProxyDispatchKeyedPostOptions,
  expectedSession: string
): Promise<void> {
  requireDispatchKeySession(await readDispatchProxyLogin(options), expectedSession);
}

export function proxyDispatchKeyedPost({
  legacyPaths = [],
  beforeSpawn,
  ...options
}: ProxyDispatchKeyedPostOptions): DispatchKeyedPost {
  const allowedLegacy = new Set(legacyPaths);
  return async ({ path, key, body, login, beforeSpawn: recordStart }) => {
    if (!login) throw new Error("Dispatch keyed POST requires a saved credential identity");
    const stdin = typeof body === "string" ? body : JSON.stringify(body);
    const legacy = allowedLegacy.has(path);
    validatePost(path, key, stdin, legacy);
    const prepare = recordStart
      ? async () => {
          await beforeSpawn?.();
          await recordStart();
        }
      : beforeSpawn;
    const result = await runProxy(
      { ...options, stdin, beforeSpawn: prepare },
      ["post", path, key, login],
      legacy ? path : undefined
    );
    const answer = decodeDispatchKeyedPostAnswer(result.stdout);
    if (result.code === 0 && answer) return answer;
    throw new Error(`Dispatch keyed POST had no HTTP reply (exit ${result.code})`);
  };
}

async function verifySocket(socket: string, readingLogin: boolean) {
  const origin = process.env.DISPATCH_URL && URL.parse(process.env.DISPATCH_URL);
  const readingHttps =
    readingLogin &&
    origin &&
    origin.protocol === "https:" &&
    !origin.username &&
    !origin.password &&
    origin.pathname === "/" &&
    !origin.search &&
    !origin.hash;
  if (
    (!readingHttps && !isolatedReportOrigin()) ||
    !isAbsolute(socket) ||
    socket !== process.env.DISPATCH_PROXY_SOCKET
  )
    throw new Error("Dispatch keyed process requires its attested proxy socket");
  const [parent, file] = await Promise.all([lstat(dirname(socket)), lstat(socket)]);
  const uid = process.getuid?.();
  if (
    !parent.isDirectory() ||
    parent.uid !== uid ||
    (parent.mode & 0o777) !== 0o700 ||
    !file.isSocket() ||
    file.uid !== uid ||
    (file.mode & 0o777) !== 0o600
  )
    throw new Error("Dispatch keyed POST requires a private proxy socket");
}

async function socketLogin(socket: string, signal: AbortSignal): Promise<string> {
  const response = await fetch(new URL(dispatchKeyCredentialPath, localOrigin), {
    unix: socket,
    headers: { Accept: "application/json" },
    redirect: "error",
    signal,
  });
  if (!response.ok) throw new Error("Dispatch did not attest the proxy credential");
  const identity: unknown = await response.json();
  if (stringField(identity, "kind") !== "agent" || !stringField(identity, "session"))
    throw new Error("Dispatch proxy did not attest its session");
  return dispatchKeyCredentialFingerprint(identity);
}

async function socketPost(
  socket: string,
  signal: AbortSignal,
  path: string,
  key: string,
  login: string,
  body: string
): Promise<DispatchKeyedPostAnswer> {
  const target = validatePost(
    path,
    key,
    body,
    process.env.OWNER_PROXY_KEYED_POST_LEGACY_PATH === path
  );
  if ((await socketLogin(socket, signal)) !== login)
    throw new Error("Dispatch proxy credential differs from the saved identity");
  const response = await fetch(target, {
    unix: socket,
    method: "POST",
    headers: {
      Accept: "application/json",
      "Content-Type": "application/json",
      "Idempotency-Key": key,
    },
    body,
    redirect: "manual",
    signal,
  });
  const raw = await response.text().catch(() => "");
  const parsed = parseJson(raw);
  const reply = parsed === undefined ? raw || null : parsed;
  const code = stringField(reply, "code");
  const replayed = response.headers.get("Idempotency-Replayed");
  return {
    status: response.status,
    ...(code && { code }),
    body: reply,
    ...(replayed && { headers: { "idempotency-replayed": replayed } }),
  };
}

if (import.meta.main) {
  try {
    const [, , socket, timeoutArgument, mode, path, key, login, ...extra] = process.argv;
    const timeout = Number(timeoutArgument);
    if (!socket || extra.length || !Number.isSafeInteger(timeout) || timeout <= 0)
      throw new Error("Invalid Dispatch keyed proxy worker arguments");
    await verifySocket(socket, mode === "login");
    const signal = AbortSignal.timeout(timeout);
    if (mode === "login" && path === undefined) {
      process.stdout.write(`${JSON.stringify(await socketLogin(socket, signal))}\n`);
    } else if (mode === "post" && path && key && login) {
      const answer = await socketPost(socket, signal, path, key, login, await Bun.stdin.text());
      process.stdout.write(`${JSON.stringify(answer)}\n`);
    } else {
      throw new Error("Invalid Dispatch keyed proxy operation");
    }
  } catch {
    process.exitCode = 1;
  }
}
