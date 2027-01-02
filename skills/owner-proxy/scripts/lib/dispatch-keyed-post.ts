import { lstat, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join } from "node:path";
import { fileURLToPath } from "node:url";
import { captureCommand } from "./commands.ts";
import {
  DispatchDestinationRefused,
  finalCreateDestination,
  legacyCreateDestination,
} from "./dispatch-visible-write.ts";
import { asObject, stringField } from "./json.ts";
import { isolatedReportOrigin } from "./report-destination.ts";
import { checkWakeDeadline, remainingWakeMs } from "./wake-deadline.ts";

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

export interface ProxyDispatchKeyedPostOptions
  extends Omit<Parameters<typeof captureCommand>[1], "stdin"> {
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
  if (!idempotencyKey.test(key)) throw new Error("Invalid Dispatch Idempotency-Key");
}

function validatePost(path: string, key: string, body: string, allowLegacy: boolean) {
  validateDispatchIdempotencyKey(key);
  if (!asObject(parseJson(body))) throw new Error("Dispatch keyed POST requires a JSON object");
  const target = URL.parse(path, localOrigin);
  const destination = finalCreateDestination(path, body);
  const final =
    destination !== undefined &&
    (path === "/api/v2/comments" ||
      path === `/api/v2/artifacts?issue=${destination.slice("dispatch://".length)}`);
  if (
    target?.href === `${localOrigin}${path}` &&
    !target.hash &&
    (final || (allowLegacy && legacyCreateDestination(path)))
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

export function proxyDispatchKeyedPost({
  legacyPaths = [],
  beforeSpawn,
  ...options
}: ProxyDispatchKeyedPostOptions): DispatchKeyedPost {
  const allowedLegacy = new Set(legacyPaths);
  return async ({ path, key, body, beforeSpawn: recordStart }) => {
    checkWakeDeadline();
    const stdin = typeof body === "string" ? body : JSON.stringify(body);
    const legacy = allowedLegacy.has(path);
    validatePost(path, key, stdin, legacy);
    const timeout = Math.ceil(Math.min(options.timeoutMs, remainingWakeMs()));
    if (!Number.isSafeInteger(timeout) || timeout <= 0)
      throw new Error("Invalid Dispatch keyed POST timeout");
    const directory = await mkdtemp(join(tmpdir(), "op-post-"));
    try {
      const socket = join(directory, "dispatch.sock");
      if (Buffer.byteLength(socket) > 107)
        throw new Error("Dispatch proxy socket path exceeds 107 bytes");
      const env: NodeJS.ProcessEnv = {
        ...(options.env ?? process.env),
        DISPATCH_TOKEN_BROKER: "1",
        OWNER_PROXY_KEYED_POST_LEGACY_PATH: legacy ? path : undefined,
      };
      delete env.DISPATCH_PROXY_SOCKET;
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
          path,
          key,
          String(timeout),
        ],
        {
          ...options,
          env,
          stdin,
          beforeSpawn: recordStart
            ? async () => {
                await beforeSpawn?.();
                await recordStart();
              }
            : beforeSpawn,
        }
      );
      if (result.dispatchRefusal) throw new DispatchDestinationRefused(result.dispatchRefusal);
      const answer = decodeDispatchKeyedPostAnswer(result.stdout);
      if (answer) return answer;
      if (result.timedOut) throw new Error("Dispatch keyed POST timed out without an HTTP reply");
      throw new Error(`Dispatch keyed POST had no HTTP reply (exit ${result.code})`);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  };
}

async function socketPost(
  socket: string,
  path: string,
  key: string,
  timeout: number,
  body: string
): Promise<DispatchKeyedPostAnswer> {
  const target = validatePost(
    path,
    key,
    body,
    process.env.OWNER_PROXY_KEYED_POST_LEGACY_PATH === path
  );
  if (
    !isolatedReportOrigin() ||
    !isAbsolute(socket) ||
    socket !== process.env.DISPATCH_PROXY_SOCKET
  )
    throw new Error("Dispatch keyed POST requires its attested proxy socket");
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
    signal: AbortSignal.timeout(timeout),
  });
  const raw = await response.text().catch(() => "");
  const parsed = parseJson(raw);
  const reply = parsed === undefined ? raw || null : parsed;
  const code = stringField(reply, "code");
  return { status: response.status, ...(code && { code }), body: reply };
}

if (import.meta.main) {
  try {
    const [, , socket, path, key, timeoutArgument] = process.argv;
    const timeout = Number(timeoutArgument);
    if (!socket || !path || !key || !Number.isSafeInteger(timeout) || timeout <= 0)
      throw new Error("Dispatch keyed POST worker requires a socket, route, key and timeout");
    const answer = await socketPost(socket, path, key, timeout, await Bun.stdin.text());
    process.stdout.write(`${JSON.stringify(answer)}\n`);
  } catch {
    process.exitCode = 1;
  }
}
