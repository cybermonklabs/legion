import { basename } from "node:path";
import {
  dispatchKeyCredentialFingerprint,
  isolatedReportOrigin,
} from "../../../../skills/owner-proxy/scripts/lib/dispatch-key-credential.ts";

async function dispatchApi(
  argv: readonly string[],
  origin: string | undefined,
  readInput: () => Promise<string>,
  signal?: AbortSignal
) {
  const [command, ...args] = argv;
  const option = (name: string) => {
    const index = args.indexOf(name);
    return index < 0 ? undefined : args[index + 1];
  };
  const path = option("--path");
  const method = option("--method") ?? "GET";
  const key = option("--idempotency-key");
  if (command !== "api" || !origin || !path?.startsWith("/")) {
    return { code: 86, stdout: "", stderr: "Expected a Dispatch API path and fixture origin\n" };
  }
  if (
    method === "POST" &&
    (option("--body-file") !== "-" || !key || !args.includes("--keyed-outcome"))
  ) {
    return {
      code: 86,
      stdout: "",
      stderr: "Expected a keyed Dispatch API create with a stdin body\n",
    };
  }
  try {
    const response = await fetch(origin + path, {
      method,
      headers: { "Content-Type": "application/json", ...(key && { "Idempotency-Key": key }) },
      body: method === "POST" ? await readInput() : undefined,
      signal,
    });
    return {
      code: response.ok ? 0 : 1,
      stdout: `${await response.text()}\n`,
      stderr: !response.ok && method === "GET" ? `dispatch: status: ${response.status}\n` : "",
    };
  } catch (error) {
    return { code: 1, stdout: "", stderr: `${error}\n` };
  }
}

interface DispatchSpawnOptions {
  cmd?: string[];
  env?: NodeJS.ProcessEnv;
  stdin?: Blob | string;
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

async function keyedWorker(
  argv: readonly string[],
  broker: boolean,
  env: NodeJS.ProcessEnv,
  readInput: () => Promise<string>,
  signal: AbortSignal
) {
  const origin = isolatedReportOrigin(env);
  const owner = broker ? argv[1] : undefined;
  const login = dispatchKeyCredentialFingerprint(
    broker
      ? { kind: "user", person: owner, session: null, service: null }
      : { kind: "agent", person: null, session: env.OMP_SESSION_ID, service: null },
    broker ? env.OWNER_PROXY_DISPATCH_GRANT_ALIAS : undefined
  );
  const [mode, path, key, expected] = broker
    ? [argv[2] === "login" ? "login" : "post", argv[2], argv[3], argv[5]]
    : argv.slice(2);
  const failed = (message: string) => ({ code: 86, stdout: "", stderr: `${message}\n` });
  if (!origin || (broker && argv[0] !== origin)) return failed("Expected the attested origin");
  if (mode === "login") return { code: 0, stdout: JSON.stringify(login), stderr: "" };
  const socket = env.OWNER_PROXY_KEYED_START_SOCKET;
  if (mode !== "post" || !path?.startsWith("/api/v2/") || !key || expected !== login || !socket) {
    return failed("Expected the final path, same login, supplied key and start socket");
  }
  const started = await fetch("http://localhost/start", { unix: socket, method: "POST", signal });
  if (started.status !== 204) return failed("The saved start was not acknowledged");
  const reply = await fetch(origin + path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "Idempotency-Key": key },
    body: await readInput(),
    signal,
  });
  const body = await reply.json();
  return {
    code: 0,
    stdout: JSON.stringify({
      status: reply.status,
      code: body?.code,
      body,
      headers: { "idempotency-replayed": reply.headers.get("Idempotency-Replayed") },
    }),
    stderr: "",
  };
}

async function sessionArtifact(
  [scope, issue, nameFlag, name, pathFlag, file, ...rest]: readonly string[],
  env: NodeJS.ProcessEnv,
  signal: AbortSignal
) {
  const origin = isolatedReportOrigin(env);
  if (
    !origin ||
    scope !== "--issue" ||
    !issue ||
    nameFlag !== "--name" ||
    !name ||
    pathFlag !== "--path" ||
    !file ||
    basename(file) !== "content.md" ||
    rest.length ||
    env.DISPATCH_TOKEN_BROKER !== "1" ||
    !env.OMP_SESSION_ID ||
    env.DISPATCH_TOKEN ||
    env.DISPATCH_TOKEN_FILE ||
    env.DISPATCH_BROKER_TOKEN_FILE ||
    env.OWNER_PROXY_DISPATCH_GRANT_ALIAS
  ) {
    return { code: 86, stdout: "", stderr: "Expected a named session artifact upload\n" };
  }
  const response = await fetch(`${origin}/api/v2/issues/${issue}/artifacts`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      name,
      content: await Bun.file(file).text(),
      actor: { kind: "session", id: env.OMP_SESSION_ID },
    }),
    signal,
  });
  const body = await response.json();
  return {
    code: response.ok ? 0 : 1,
    stdout: response.ok ? JSON.stringify(body) : `${body.code}: ${body.error}\n`,
    stderr: "",
  };
}

export function installWakeProbeDispatchTransport(
  observeBroker?: (command: readonly string[]) => void
): void {
  const spawn = Bun.spawn;
  Bun.spawn = ((...args: unknown[]) => {
    const options = args[0] as DispatchSpawnOptions | undefined;
    const command = options?.cmd;
    if (!command) return Reflect.apply(spawn, Bun, args);
    const [bin, mode] = command;
    if (bin === "agent-secrets") observeBroker?.(command);
    const separator = command.indexOf("--");
    const worker = separator < 0 ? undefined : basename(command[separator + 2] ?? "");
    const proxy = bin === "dispatch" && mode === "proxy" && worker === "dispatch-keyed-post.ts";
    const broker = bin === "agent-secrets" && worker === "dispatch-keyed-artifact.ts";
    const sessionUpload = bin === "dispatch" && mode === "artifact";
    if (!proxy && !broker && !sessionUpload && !(bin === "dispatch" && mode === "api")) {
      return Reflect.apply(spawn, Bun, args);
    }
    const abort = new AbortController();
    const env = options.env ?? process.env;
    const readInput = () =>
      options.stdin instanceof Blob ? options.stdin.text() : Promise.resolve(options.stdin ?? "");
    const result = (
      proxy || broker
        ? keyedWorker(command.slice(separator + 3), broker, env, readInput, abort.signal)
        : sessionUpload
          ? sessionArtifact(command.slice(2), env, abort.signal)
          : dispatchApi(command.slice(1), env.DISPATCH_URL, readInput, abort.signal)
    ).catch((error: unknown) => ({ code: 86, stdout: "", stderr: `${error}\n` }));
    return {
      exited: result.then(({ code }) => code),
      stdout: outputStream(result.then(({ stdout }) => stdout)),
      stderr: outputStream(result.then(({ stderr }) => stderr)),
      kill: () => abort.abort(),
    };
  }) as typeof Bun.spawn;
}

if (import.meta.main) {
  const { code, stdout, stderr } = await dispatchApi(
    Bun.argv.slice(2),
    process.env.DISPATCH_URL,
    () => Bun.stdin.text()
  );
  if (stdout) process.stdout.write(stdout);
  if (stderr) process.stderr.write(stderr);
  process.exitCode = code;
}
