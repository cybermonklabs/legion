import { AsyncResource } from "node:async_hooks";
import { chmodSync, lstatSync, readFileSync } from "node:fs";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, dirname, isAbsolute, join } from "node:path";
import { fileURLToPath } from "node:url";
import { artifactPostDestination } from "./dispatch-artifact-route.ts";
import {
  dispatchDeliveryAttemptId,
  finalCreateScope,
  finalDispatchAskPath,
} from "./dispatch-create-journal.ts";
import { dispatchOwnSessionEnv } from "./dispatch-key-credential.ts";
import { asObject } from "./json.ts";

export interface DispatchRefusal {
  destination: string;
  reason: string;
}

export class DispatchDestinationRefused extends Error {
  constructor(readonly refusal: DispatchRefusal) {
    super(refusal.reason);
  }
}

type Environment = Readonly<Record<string, string | undefined>>;

export interface KeyedProcessOptions {
  timeoutMs: number;
  cwd?: string;
  env?: Record<string, string | undefined>;
  stdin?: string;
}

export interface KeyedCommandResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
  dispatchRefusal?: DispatchRefusal;
}

export interface KeyedRuntimeDependencies {
  collectProcess(command: string[], options: KeyedProcessOptions): Promise<KeyedCommandResult>;
  withVisibleWrite<T>(destination: string, run: () => Promise<T>, env: Environment): Promise<T>;
  checkDeadline(): void;
  remainingMs(): number;
}

interface KeyedLaunchOptions extends KeyedProcessOptions {
  beforeSpawn?(): Promise<void>;
  recordStart?(): Promise<void>;
}

export interface KeyedCommandRuntime
  extends Pick<KeyedRuntimeDependencies, "checkDeadline" | "remainingMs"> {
  capture(cmd: string[], options: KeyedLaunchOptions): Promise<KeyedCommandResult>;
}

export interface KeyedCaptureOptions extends KeyedLaunchOptions {
  runtime: KeyedCommandRuntime;
}

const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;
const objectId = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const commentTargets = ["issue", "artifact", "agent", "reply_to", "ask"] as const;
const proxyWorker = fileURLToPath(new URL("./dispatch-keyed-post.ts", import.meta.url));
const artifactWorker = fileURLToPath(new URL("./dispatch-keyed-artifact.ts", import.meta.url));
const startSocketEnv = "OWNER_PROXY_KEYED_START_SOCKET";
const startEndpoint = "http://localhost/start";

export function finalDispatchCommentDestination(
  path: string | undefined,
  body: string | undefined
) {
  if (path !== "/api/v2/comments" || body === undefined) return;
  let target: Record<string, unknown> | null;
  try {
    target = asObject(JSON.parse(body));
  } catch {
    return;
  }
  const selected = commentTargets.filter((field) => target?.[field] !== undefined);
  const [field] = selected;
  if (!field || selected.length !== 1) return;
  const value = target?.[field];
  if (typeof value !== "string") return;
  if (field === "issue") return issueKey.test(value) ? `dispatch://${value}` : undefined;
  if (field === "agent" && value.trim()) return `dispatch://agent/${encodeURIComponent(value)}`;
  if (objectId.test(value))
    return `dispatch://${field === "reply_to" ? "comment" : field}/${value}`;
}

export function finalDispatchJournalDestination(path: string, body: string): string | undefined {
  if (path !== finalDispatchAskPath && dispatchDeliveryAttemptId(path) === undefined) return;
  try {
    const request = asObject(JSON.parse(body));
    if (request) return finalCreateScope(path, request);
  } catch {
    return;
  }
}

export function legacyDispatchCommentDestination(path: string) {
  const match = /^\/api\/v[12]\/(issues|artifacts)\/([^/?]+)\/comments$/.exec(path);
  if (match?.[1] === "issues" && issueKey.test(match[2])) return `dispatch://${match[2]}`;
  if (match?.[1] === "artifacts" && objectId.test(match[2]))
    return `dispatch://artifact/${match[2]}`;
}

type Admission = { destination?: string; requiresVerifiedStart?: true };

function proxyAdmission(cmd: readonly string[], stdin?: string): Admission | undefined {
  const [
    bin,
    command,
    flag,
    socket,
    separator,
    runtime,
    worker,
    childSocket,
    timeout,
    mode,
    path,
    key,
    login,
  ] = cmd;
  if (
    bin !== "dispatch" ||
    command !== "proxy" ||
    flag !== "--socket" ||
    !socket ||
    !isAbsolute(socket) ||
    separator !== "--" ||
    runtime !== process.execPath ||
    worker !== proxyWorker ||
    childSocket !== socket ||
    !timeout
  )
    return;
  if (mode === "login" && cmd.length === 10 && stdin === undefined) return {};
  if (mode !== "post" || cmd.length !== 13 || !path || !key || !login || stdin === undefined)
    return;
  const destination =
    finalDispatchCommentDestination(path, stdin) ??
    finalDispatchJournalDestination(path, stdin) ??
    legacyDispatchCommentDestination(path);
  if (destination) return { destination, requiresVerifiedStart: true };
}

function artifactAdmission(
  cmd: readonly string[],
  env: Environment,
  stdin?: string
): Admission | undefined {
  const [
    bin,
    grant,
    reasonFlag,
    reason,
    ttlFlag,
    ttl,
    waitFlag,
    wait,
    separator,
    runtime,
    worker,
    origin,
    owner,
    path,
    key,
    mode,
    login,
  ] = cmd;
  const alias = env.OWNER_PROXY_DISPATCH_GRANT_ALIAS;
  if (
    bin !== "agent-secrets" ||
    !alias ||
    !/^[A-Z][A-Z0-9_]*$/.test(alias) ||
    grant !== `${alias}=DISPATCH_TOKEN` ||
    reasonFlag !== "--reason" ||
    !reason ||
    ttlFlag !== "--ttl" ||
    !ttl ||
    waitFlag !== "--wait" ||
    wait !== "0s" ||
    separator !== "--" ||
    runtime !== process.execPath ||
    worker !== artifactWorker ||
    !origin ||
    origin !== env.DISPATCH_URL ||
    !owner
  )
    return;
  if (cmd.length === 14 && path === "login" && stdin === undefined) return {};
  if (cmd.length !== 17 || !path || !key || !login || stdin === undefined) return;
  const ledger = mode === "ledger" || mode === "legacy-ledger";
  const legacy = mode === "legacy" || mode === "legacy-ledger";
  if (!ledger && !legacy && mode !== "visible") return;
  const destination = artifactPostDestination(path, stdin, ledger, legacy);
  if (destination)
    return { destination: ledger ? undefined : destination, requiresVerifiedStart: true };
}

function validArtifactOwner(flag: string | undefined, target: string | undefined): boolean {
  return (
    !!target &&
    ((flag === "--issue" && issueKey.test(target)) ||
      (flag === "--project" && /^[A-Z][A-Z0-9]*$/.test(target)))
  );
}

function sessionArtifactAdmission(
  cmd: readonly string[],
  env: Environment,
  stdin?: string
): Admission | undefined {
  const [bin, command, scope, target, nameFlag, name, pathFlag, path, ...rest] = cmd;
  if (
    bin !== "dispatch" ||
    command !== "artifact" ||
    stdin !== undefined ||
    env.DISPATCH_TOKEN_BROKER !== "1" ||
    !validArtifactOwner(scope, target) ||
    nameFlag !== "--name" ||
    !name ||
    !/^[^/\\\p{Cc}]+\.(?:md|markdown)$/iu.test(name) ||
    pathFlag !== "--path" ||
    !path ||
    !isAbsolute(path) ||
    basename(path) !== "content.md" ||
    !basename(dirname(path)).startsWith("op-artifact-")
  )
    return;
  const parent = lstatSync(dirname(path));
  const file = lstatSync(path);
  const uid = process.getuid?.();
  if (
    !parent.isDirectory() ||
    parent.uid !== uid ||
    (parent.mode & 0o777) !== 0o700 ||
    !file.isFile() ||
    file.uid !== uid ||
    file.nlink !== 1 ||
    (file.mode & 0o777) !== 0o600 ||
    file.size > 1024 * 1024
  )
    return;
  const flags = rest[0] === "--summary" && rest[1] !== undefined ? rest.slice(2) : rest;
  if (flags.length) {
    const [force, tokenFlag, token] = flags;
    if (flags.length !== 3 || force !== "--force" || tokenFlag !== "--precondition-json" || !token)
      return;
    const precondition = asObject(JSON.parse(token));
    if (
      !precondition ||
      Object.keys(precondition).length !== 1 ||
      typeof precondition.document !== "string" ||
      !precondition.document
    )
      return;
  }
  if (env.OWNER_PROXY_SESSION_ARTIFACT_LEDGER === "1") {
    const day = /^owner-proxy-record-(\d{4}-\d\d-\d\d)\.md$/.exec(name)?.[1];
    if (
      scope === "--project" &&
      !rest.length &&
      day &&
      readFileSync(path, "utf8") === `# Owner proxy record ${day}\n`
    )
      return {};
    return;
  }
  return { destination: `dispatch://${target}` };
}

function sessionArtifactMutationAdmission(
  cmd: readonly string[],
  env: Environment,
  stdin?: string
): Admission | undefined {
  const [bin, command, scope, target, artifactFlag, id, ...args] = cmd;
  if (
    bin !== "dispatch" ||
    env.DISPATCH_TOKEN_BROKER !== "1" ||
    env.OWNER_PROXY_SESSION_ARTIFACT_LEDGER === "1" ||
    !validArtifactOwner(scope, target) ||
    artifactFlag !== "--artifact" ||
    !id ||
    !objectId.test(id)
  )
    return;
  const destination = `dispatch://artifact/${id}`;
  if (command === "request-approval") {
    const [summaryFlag, summary] = args;
    if (
      stdin === undefined &&
      args.length === 2 &&
      summaryFlag === "--summary" &&
      summary?.trim() &&
      summary.length <= 1_000
    )
      return { destination };
    return;
  }
  if (command !== "doc-edit" || stdin === undefined) return;
  const [opsFlag, code, preconditionFlag, token, ...rest] = args;
  if (
    opsFlag !== "--ops-json-file" ||
    code !== "-" ||
    preconditionFlag !== "--precondition-json" ||
    !token
  )
    return;
  const summary = rest[0] === "--summary" ? rest[1] : undefined;
  const remaining = summary === undefined ? rest : rest.slice(2);
  const [countFlag, count] = remaining;
  if (
    remaining.length &&
    (remaining.length !== 2 || countFlag !== "--delete-count" || !count || !/^\d+$/.test(count))
  )
    return;
  const body = JSON.stringify({
    ops: JSON.parse(stdin),
    precondition: JSON.parse(token),
    summary,
    delete_count: count === undefined ? undefined : Number(count),
  });
  if (artifactPostDestination(`/api/v2/artifacts/${id}/edits`, body)) return { destination };
}

export function verifyPrivateDispatchSocket(socket: string): void {
  if (!isAbsolute(socket)) throw new Error("Dispatch keyed POST requires a private socket");
  const parent = lstatSync(dirname(socket));
  const file = lstatSync(socket);
  const uid = process.getuid?.();
  if (
    !parent.isDirectory() ||
    parent.uid !== uid ||
    (parent.mode & 0o777) !== 0o700 ||
    !file.isSocket() ||
    file.uid !== uid ||
    (file.mode & 0o777) !== 0o600
  ) {
    throw new Error("Dispatch keyed POST requires a private socket");
  }
}

export async function recordVerifiedDispatchStart(signal?: AbortSignal): Promise<void> {
  const socket = process.env[startSocketEnv];
  if (!socket) throw new Error("Dispatch keyed POST requires a start callback");
  verifyPrivateDispatchSocket(socket);
  const response = await fetch(startEndpoint, {
    unix: socket,
    method: "POST",
    redirect: "error",
    signal,
  });
  if (response.status !== 204) throw new Error("Dispatch keyed POST start was refused");
}

async function withDispatchStartSocket(
  checkDeadline: () => void,
  recordStart: () => Promise<void>,
  launch: (socket: string) => Promise<KeyedCommandResult>
): Promise<KeyedCommandResult> {
  const directory = await mkdtemp(join(tmpdir(), "op-start-"));
  try {
    const socket = join(directory, "start.sock");
    if (Buffer.byteLength(socket) > 107)
      throw new Error("Dispatch start socket path exceeds 107 bytes");
    const acknowledge = AsyncResource.bind(async () => {
      try {
        checkDeadline();
        await recordStart();
        checkDeadline();
        return new Response(null, { status: 204 });
      } catch {
        return new Response(null, { status: 403 });
      }
    });
    let pending: Promise<Response> | undefined;
    const server = Bun.serve({
      unix: socket,
      fetch(request) {
        if (pending || request.method !== "POST" || request.url !== startEndpoint)
          return new Response(null, { status: 403 });
        pending = acknowledge();
        return pending;
      },
    });
    try {
      chmodSync(socket, 0o600);
      return await launch(socket);
    } finally {
      await server.stop(true);
      await pending;
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

export function createDispatchKeyedRuntime({
  collectProcess,
  withVisibleWrite,
  checkDeadline,
  remainingMs,
}: KeyedRuntimeDependencies): KeyedCommandRuntime {
  return {
    checkDeadline,
    remainingMs,
    async capture(cmd, { beforeSpawn, recordStart, ...configured }) {
      checkDeadline();
      const env =
        cmd[0] === "dispatch"
          ? dispatchOwnSessionEnv(configured.env)
          : { ...(configured.env ?? process.env) };
      delete env[startSocketEnv];
      try {
        const admission =
          proxyAdmission(cmd, configured.stdin) ??
          artifactAdmission(cmd, env, configured.stdin) ??
          sessionArtifactAdmission(cmd, env, configured.stdin) ??
          sessionArtifactMutationAdmission(cmd, env, configured.stdin);
        if (!admission) throw new Error("Unsupported Dispatch keyed command");
        if (recordStart && !admission.requiresVerifiedStart)
          throw new Error("Unexpected Dispatch keyed start callback");
        const spawn = async () => {
          checkDeadline();
          if (admission.requiresVerifiedStart && typeof recordStart !== "function")
            throw new Error("Dispatch keyed POST requires a durable start callback");
          await beforeSpawn?.();
          const collect = (childEnv: Record<string, string | undefined>) => {
            checkDeadline();
            const timeoutMs = Math.ceil(Math.min(configured.timeoutMs, remainingMs()));
            if (!Number.isSafeInteger(timeoutMs) || timeoutMs <= 0)
              throw new Error("Invalid Dispatch keyed command timeout");
            return collectProcess(cmd, { ...configured, env: childEnv, timeoutMs });
          };
          return recordStart
            ? withDispatchStartSocket(checkDeadline, recordStart, (socket) =>
                collect({ ...env, [startSocketEnv]: socket })
              )
            : collect(env);
        };
        const result = admission.destination
          ? await withVisibleWrite(admission.destination, spawn, env)
          : await spawn();
        checkDeadline();
        return result;
      } catch (error) {
        checkDeadline();
        return {
          code: 77,
          stdout: "",
          stderr: String(error),
          timedOut: false,
          ...(error instanceof DispatchDestinationRefused && { dispatchRefusal: error.refusal }),
        };
      }
    },
  };
}

export function captureCommand(
  cmd: string[],
  { runtime, ...options }: KeyedCaptureOptions
): Promise<KeyedCommandResult> {
  return runtime.capture(cmd, options);
}
