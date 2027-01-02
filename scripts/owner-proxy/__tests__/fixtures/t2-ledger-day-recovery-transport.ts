import assert from "node:assert/strict";
import { basename } from "node:path";
import {
  dispatchKeyCredentialFingerprint,
  dispatchKeyCredentialPath,
} from "../../../../skills/owner-proxy/scripts/lib/dispatch-key-credential.ts";
import { verifyPrivateDispatchSocket } from "../../../../skills/owner-proxy/scripts/lib/dispatch-keyed-command.ts";
import { installMonitoringPublishFixture } from "./monitoring.ts";

installMonitoringPublishFixture(process.env.FIXTURE_START_NONCE);

interface SpawnOptions {
  cmd?: string[];
  env?: NodeJS.ProcessEnv;
  stdin?: Blob | "ignore";
}

function answer(code: number, stdout = "", stderr = "") {
  return { code, stdout, stderr };
}

function brokerReply([command, ...args]: string[], options: SpawnOptions, signal: AbortSignal) {
  if (command === "self") return answer(0, '{"grants":[],"pending_requests":[]}\n');
  if (command === "DATADOG_HOST_INTAKE=DD_API_KEY") return answer(0);
  const dispatch = args.indexOf("dispatch");
  if (dispatch !== -1) return dispatchReply(args.slice(dispatch + 1), options, signal);
  return answer(2, "", `Unexpected day-recovery broker command: ${JSON.stringify(args)}\n`);
}

function sessionHeaders(env: NodeJS.ProcessEnv) {
  assert.equal(env.DISPATCH_TOKEN_BROKER, "1");
  assert.equal(env.DISPATCH_TOKEN, undefined);
  assert.equal(env.DISPATCH_TOKEN_FILE, undefined);
  assert.equal(env.DISPATCH_BROKER_TOKEN_FILE, undefined);
  assert.ok(env.OMP_SESSION_ID);
  return { Authorization: `Bearer fixture-session:${env.OMP_SESSION_ID}` };
}

async function proxyReply(
  [socketFlag, socket, separator, runtime, worker, workerSocket, timeout, ...workerArgs]: string[],
  env: NodeJS.ProcessEnv,
  stdin: SpawnOptions["stdin"],
  signal: AbortSignal
) {
  assert.equal(socketFlag, "--socket");
  assert.equal(separator, "--");
  assert.equal(runtime, process.execPath);
  assert.equal(basename(worker ?? ""), "dispatch-keyed-post.ts");
  assert.equal(workerSocket, socket);
  assert.ok(socket && timeout && env.DISPATCH_URL);
  assert.equal(env.DISPATCH_PROXY_SOCKET, undefined);
  const headers = new Headers(sessionHeaders(env));
  const identity = await fetch(env.DISPATCH_URL + dispatchKeyCredentialPath, { headers, signal });
  assert.ok(identity.ok);
  const login = dispatchKeyCredentialFingerprint(await identity.json());
  const [mode, path, key, savedLogin] = workerArgs;
  if (mode === "login") {
    assert.equal(workerArgs.length, 1);
    assert.equal(stdin, "ignore");
    return answer(0, JSON.stringify(login));
  }
  assert.equal(mode, "post");
  assert.equal(workerArgs.length, 4);
  assert.equal(path, "/api/v2/comments");
  assert.ok(key && stdin instanceof Blob);
  assert.equal(savedLogin, login);

  const startSocket = env.OWNER_PROXY_KEYED_START_SOCKET;
  assert.ok(startSocket);
  verifyPrivateDispatchSocket(startSocket);
  const start = await fetch("http://localhost/start", {
    unix: startSocket,
    method: "POST",
    redirect: "error",
    signal,
  });
  assert.equal(start.status, 204);
  headers.set("Content-Type", "application/json");
  headers.set("Idempotency-Key", key);
  const response = await fetch(env.DISPATCH_URL + path, {
    method: "POST",
    headers,
    body: stdin,
    redirect: "error",
    signal,
  });
  const body = await response.json();
  return answer(0, JSON.stringify({ status: response.status, code: body?.code, body }));
}

async function dispatchReply(
  [command, ...args]: string[],
  { env = process.env, stdin }: SpawnOptions,
  signal: AbortSignal
) {
  const option = (name: string) => {
    const index = args.indexOf(name);
    return index < 0 ? undefined : args[index + 1];
  };
  const input = () => (stdin instanceof Blob ? stdin.text() : "");
  let path = option("--path");
  let method = option("--method") ?? "GET";
  let body: string | undefined;
  const headers = new Headers();
  switch (command) {
    case "api":
      if (method === "POST") body = await input();
      break;
    case "proxy":
      return proxyReply(args, env, stdin, signal);
    case "artifact": {
      const [scope, project, nameFlag, name, pathFlag, source] = args;
      assert.equal(args.length, 6);
      assert.equal(stdin, "ignore");
      assert.equal(scope, "--project");
      assert.equal(project, "PROBE");
      assert.equal(nameFlag, "--name");
      assert.ok(name);
      assert.equal(pathFlag, "--path");
      assert.ok(source && basename(source) === "content.md");
      assert.equal(env.OWNER_PROXY_SESSION_ARTIFACT_LEDGER, "1");
      assert.equal(env.OWNER_PROXY_KEYED_START_SOCKET, undefined);
      headers.set("Authorization", sessionHeaders(env).Authorization);
      path = `/api/v2/artifacts?project=${project}`;
      method = "POST";
      body = JSON.stringify({
        name,
        content: await Bun.file(source).text(),
        actor: { kind: "session", id: env.OMP_SESSION_ID },
      });
      break;
    }
    case "doc-edit":
      path = `/fixture/edit/${option("--artifact")}`;
      method = "PUT";
      body = JSON.stringify({
        ...JSON.parse(await input())[0],
        ...JSON.parse(option("--precondition-json") ?? "null"),
      });
      break;
    default:
      return answer(88, "", `Unexpected day-recovery Dispatch command: ${command}\n`);
  }
  if (!path?.startsWith("/") || !env.DISPATCH_URL)
    return answer(88, "", "Expected a day-recovery Dispatch path and fixture origin\n");
  const key = option("--idempotency-key");
  if (key) headers.set("Idempotency-Key", key);
  if (body !== undefined) headers.set("Content-Type", "application/json");
  const response = await fetch(env.DISPATCH_URL + path, { method, headers, body, signal });
  const text = await response.text();
  if (command === "artifact" && response.ok && !text.trim())
    return answer(1, "", "Fixture artifact response ended before a receipt\n");
  if (response.ok) return answer(0, `${text}\n`);
  const json = JSON.parse(text);
  return answer(
    1,
    `${typeof json === "string" ? json : text}\n`,
    `dispatch: status: ${response.status}\n`
  );
}

function outputStream(output: Promise<string>): ReadableStream<Uint8Array> {
  let cancelled = false;
  return new ReadableStream({
    async pull(controller) {
      const text = await output;
      if (cancelled) return;
      if (text) controller.enqueue(Buffer.from(text));
      controller.close();
    },
    cancel() {
      cancelled = true;
    },
  });
}

const at = Date.parse(process.env.OWNER_PROXY_DAY_RECOVERY_AT ?? "");
if (!Number.isFinite(at)) throw new Error("Missing day-recovery fixture time");
Date.now = () => at;
globalThis.Date = new Proxy(Date, {
  construct(target, args, newTarget) {
    return Reflect.construct(target, args.length ? args : [at], newTarget);
  },
});

const spawn = Bun.spawn;
Bun.spawn = ((...args: unknown[]) => {
  const first = args[0] as SpawnOptions | string[] | undefined;
  const options = Array.isArray(first) ? ((args[1] ?? {}) as SpawnOptions) : (first ?? {});
  const [executable, ...argv] = (Array.isArray(first) ? first : options.cmd) ?? [];
  if (executable !== "dispatch" && executable !== "agent-secrets")
    return Reflect.apply(spawn, Bun, args);
  const abort = new AbortController();
  const result = Promise.resolve()
    .then(() =>
      executable === "dispatch"
        ? dispatchReply(argv, options, abort.signal)
        : brokerReply(argv, options, abort.signal)
    )
    .catch((error: unknown) => answer(1, "", `${error}\n`));
  return {
    exited: result.then(({ code }) => code),
    stdout: outputStream(result.then(({ stdout }) => stdout)),
    stderr: outputStream(result.then(({ stderr }) => stderr)),
    kill: () => abort.abort(),
  };
}) as typeof Bun.spawn;
