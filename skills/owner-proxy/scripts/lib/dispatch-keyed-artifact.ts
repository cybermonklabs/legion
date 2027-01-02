import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  artifactPostDestination,
  type SessionArtifactOwner,
  sessionArtifactMutation,
} from "./dispatch-artifact-route.ts";
import {
  dispatchKeyCredentialFingerprint,
  dispatchKeyCredentialPath,
  dispatchOwnSessionEnv,
  isolatedReportOrigin,
} from "./dispatch-key-credential.ts";
import {
  captureCommand,
  DispatchDestinationRefused,
  type KeyedCommandResult,
} from "./dispatch-keyed-command.ts";
import {
  decodeDispatchKeyedPostAnswer,
  type DispatchKeyedPost,
  type DispatchKeyedPostAnswer,
  type DispatchKeyedPostRequest,
  readDispatchProxyLogin,
  validateDispatchIdempotencyKey,
} from "./dispatch-keyed-post.ts";
import { asObject, stringField } from "./json.ts";

export { artifactPostDestination } from "./dispatch-artifact-route.ts";

export interface BrokerDispatchArtifactOptions
  extends Omit<Parameters<typeof captureCommand>[1], "stdin"> {
  mode?: "broker";
  origin: string;
  secret: string;
  expectedOwner: string;
  grantTtlMs: number;
  reason: string;
  ledgerOnly?: boolean;
  legacyPaths?: readonly string[];
}

export interface SessionDispatchArtifactOptions
  extends Omit<Parameters<typeof captureCommand>[1], "stdin"> {
  mode: "session";
  origin: string;
  ledgerOnly?: boolean;
  owner?: SessionArtifactOwner;
}

export interface SessionDispatchArtifactAnswer {
  kind: "readback_required";
  command: KeyedCommandResult;
}

export type SessionDispatchArtifactPost = (
  request: Omit<DispatchKeyedPostRequest, "key">
) => Promise<SessionDispatchArtifactAnswer>;

const workerPath = fileURLToPath(import.meta.url);
const modes = ["visible", "ledger", "legacy", "legacy-ledger"] as const;
type PostMode = (typeof modes)[number];

function artifactOrigin(input: string, env: NodeJS.ProcessEnv): string {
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
  ) {
    throw new Error("Dispatch artifact writes require an HTTPS origin or attested loopback");
  }
  return origin.origin;
}

async function runBroker(
  {
    origin: configuredOrigin,
    secret,
    expectedOwner,
    grantTtlMs,
    reason,
    env: configuredEnv,
    cwd,
    timeoutMs,
    runtime,
  }: BrokerDispatchArtifactOptions,
  args: ["login"] | [path: string, key: string, mode: PostMode, login: string],
  stdin?: string,
  beforeSpawn?: () => Promise<void>
): Promise<string> {
  const env = { ...(configuredEnv ?? process.env) };
  delete env.DISPATCH_TOKEN;
  const origin = artifactOrigin(configuredOrigin, env);
  if (!expectedOwner.trim()) throw new Error("Dispatch artifact writes require an expected owner");
  env.DISPATCH_URL = origin;
  env.OWNER_PROXY_DISPATCH_GRANT_ALIAS = secret;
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
      ...args,
    ],
    { cwd, timeoutMs, runtime, stdin, beforeSpawn, env }
  );
  if (result.dispatchRefusal) throw new DispatchDestinationRefused(result.dispatchRefusal);
  if (result.timedOut) throw new Error("Dispatch artifact broker worker timed out without a reply");
  if (result.code !== 0)
    throw new Error(`Dispatch artifact broker worker failed (exit ${result.code})`);
  return result.stdout;
}

export async function readDispatchArtifactLogin(
  options: BrokerDispatchArtifactOptions | SessionDispatchArtifactOptions
): Promise<string> {
  if (options.mode === "session") {
    const env = { ...(options.env ?? process.env) };
    env.DISPATCH_URL = artifactOrigin(options.origin, env);
    return readDispatchProxyLogin({ ...options, env });
  }
  const stdout = await runBroker(options, ["login"], undefined, options.beforeSpawn);
  const login: unknown = JSON.parse(stdout);
  if (typeof login !== "string" || !login)
    throw new Error("Dispatch artifact broker did not attest a login");
  return login;
}

function validatePost(path: string, key: string, body: string, mode: PostMode): void {
  validateDispatchIdempotencyKey(key);
  const ledgerOnly = mode === "ledger" || mode === "legacy-ledger";
  const allowLegacy = mode === "legacy" || mode === "legacy-ledger";
  if (!artifactPostDestination(path, body, ledgerOnly, allowLegacy)) {
    throw new Error("Unsupported Dispatch artifact POST route or body");
  }
}

export function brokerDispatchArtifactPost(
  options: BrokerDispatchArtifactOptions
): DispatchKeyedPost {
  const allowedLegacy = new Set(options.legacyPaths);
  const { beforeSpawn, ledgerOnly } = options;
  return async ({ path, key, body, login, beforeSpawn: recordStart }) => {
    if (!login) throw new Error("Dispatch artifact POST requires the saved credential identity");
    const stdin = typeof body === "string" ? body : JSON.stringify(body);
    const legacy = allowedLegacy.has(path);
    const mode = ledgerOnly ? (legacy ? "legacy-ledger" : "ledger") : legacy ? "legacy" : "visible";
    validatePost(path, key, stdin, mode);
    const prepare = recordStart
      ? async () => {
          await beforeSpawn?.();
          await recordStart();
        }
      : beforeSpawn;
    const answer = decodeDispatchKeyedPostAnswer(
      await runBroker(options, [path, key, mode, login], stdin, prepare)
    );
    if (!answer) throw new Error("Dispatch artifact broker worker returned an invalid HTTP reply");
    return answer;
  };
}

export function sessionDispatchArtifactPost(
  options: SessionDispatchArtifactOptions
): SessionDispatchArtifactPost {
  const { ledgerOnly, beforeSpawn, timeoutMs, cwd, runtime } = options;
  return async ({ path, body, login, beforeSpawn: recordStart }) => {
    const raw = typeof body === "string" ? body : JSON.stringify(body);
    const input = asObject(parseBody(raw));
    if (!input) throw new Error("Unsupported Dispatch session artifact body");
    const savedActor = asObject(input.actor);
    const savedIdentity = login ? asObject(parseBody(login)) : null;
    if (
      savedIdentity?.kind !== "agent" ||
      !savedIdentity.session ||
      savedActor?.kind !== "session" ||
      savedActor.id !== savedIdentity.session
    ) {
      throw new Error("Dispatch session artifact actor differs from the saved credential identity");
    }

    const env = dispatchOwnSessionEnv(options.env);
    env.DISPATCH_URL = artifactOrigin(options.origin, env);
    delete env.OWNER_PROXY_DISPATCH_GRANT_ALIAS;
    delete env.OWNER_PROXY_SESSION_ARTIFACT_LEDGER;
    if (ledgerOnly) env.OWNER_PROXY_SESSION_ARTIFACT_LEDGER = "1";

    runtime.checkDeadline();
    const send = async (
      command: string[],
      stdin?: string
    ): Promise<SessionDispatchArtifactAnswer> => {
      let attested = false;
      const result = await captureCommand(command, {
        runtime,
        cwd,
        timeoutMs,
        env,
        stdin,
        beforeSpawn: async () => {
          await beforeSpawn?.();
          if ((await readDispatchProxyLogin({ runtime, cwd, timeoutMs, env })) !== login)
            throw new Error("Dispatch session artifact credential differs from the saved identity");
          await recordStart?.();
          attested = true;
        },
      });
      if (result.dispatchRefusal) throw new DispatchDestinationRefused(result.dispatchRefusal);
      if (!attested)
        throw new Error("Dispatch session artifact command stopped before it could send");
      return { kind: "readback_required", command: result };
    };
    const mutation = !ledgerOnly && sessionArtifactMutation(path, input, options.owner);
    if (mutation) return send(mutation.command, mutation.stdin);
    if (!path.startsWith("/api/v2/artifacts?") || !artifactPostDestination(path, raw, ledgerOnly))
      throw new Error("Unsupported Dispatch session artifact route or body");
    const params = new URLSearchParams(path.slice(path.indexOf("?") + 1));
    const issue = params.get("issue");
    const scope = issue ?? params.get("project");
    if (!scope || params.size !== 1)
      throw new Error("Dispatch session artifact uploads require an issue or project");

    const directory = await mkdtemp(join(tmpdir(), "op-artifact-"));
    try {
      const file = join(directory, "content.md");
      await writeFile(file, stringField(input, "content"), { mode: 0o600, flag: "wx" });
      const command = [
        "dispatch",
        "artifact",
        issue ? "--issue" : "--project",
        scope,
        "--name",
        stringField(input, "name"),
        "--path",
        file,
      ];
      if (typeof input.summary === "string") command.push("--summary", input.summary);
      if (input.precondition !== undefined)
        command.push("--force", "--precondition-json", JSON.stringify(input.precondition));
      return await send(command);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  };
}

function parseBody(raw: string): unknown {
  try {
    return JSON.parse(raw);
  } catch {
    return raw || null;
  }
}

async function verifyCredential(origin: string, owner: string, headers: Headers): Promise<string> {
  const response = await fetch(new URL(dispatchKeyCredentialPath, origin), {
    headers,
    redirect: "error",
  });
  if (!response.ok) throw new Error("Dispatch did not attest the artifact worker credential");
  const identity: unknown = await response.json();
  const fingerprint = dispatchKeyCredentialFingerprint(
    identity,
    process.env.OWNER_PROXY_DISPATCH_GRANT_ALIAS
  );
  if (stringField(identity, "person") !== owner.trim().toLowerCase()) {
    throw new Error("Dispatch artifact worker credential belongs to a different owner");
  }
  return fingerprint;
}

async function postArtifact(
  origin: string,
  target: string,
  key: string,
  body: string,
  headers: Headers
): Promise<DispatchKeyedPostAnswer> {
  headers.set("Content-Type", "application/json");
  headers.set("Idempotency-Key", key);
  const response = await fetch(new URL(target, origin), {
    method: "POST",
    body,
    headers,
    redirect: "manual",
  });
  const reply = parseBody(await response.text());
  const code = stringField(reply, "code");
  const replayed = response.headers.get("Idempotency-Replayed");
  return {
    status: response.status,
    ...(code && { code }),
    body: reply,
    ...(replayed && { headers: { "idempotency-replayed": replayed } }),
  };
}

async function worker([inputOrigin, owner, path, key, mode, login, ...extra]: string[]) {
  if (!inputOrigin || !owner?.trim() || !path || extra.length)
    throw new Error("Invalid Dispatch artifact worker arguments");
  const origin = artifactOrigin(inputOrigin, process.env);
  const token = process.env.DISPATCH_TOKEN?.trim();
  if (!token) throw new Error("Dispatch artifact worker received no credential");
  const headers = new Headers({ Authorization: `Bearer ${token}`, Accept: "application/json" });
  if (path === "login" && key === undefined) return verifyCredential(origin, owner, headers);
  if (!key || !login || !mode || !modes.includes(mode as PostMode)) {
    throw new Error("Invalid Dispatch artifact POST worker arguments");
  }
  const body = await Bun.stdin.text();
  validatePost(path, key, body, mode as PostMode);
  if ((await verifyCredential(origin, owner, headers)) !== login) {
    throw new Error("Dispatch artifact worker credential no longer matches the saved identity");
  }
  return postArtifact(origin, path, key, body, headers);
}

if (import.meta.main) {
  try {
    process.stdout.write(`${JSON.stringify(await worker(process.argv.slice(2)))}\n`);
  } catch {
    process.exitCode = 1;
  }
}
