import { installMonitoringPublishFixture } from "./monitoring.ts";

installMonitoringPublishFixture(process.env.FIXTURE_START_NONCE);

interface SpawnOptions {
  cmd?: string[];
  env?: NodeJS.ProcessEnv;
  stdin?: Blob | string;
}

function answer(code: number, stdout = "", stderr = "") {
  return { code, stdout, stderr };
}

function brokerReply([command, ...args]: string[]) {
  if (command === "self") return answer(0, '{"grants":[],"pending_requests":[]}\n');
  if (command === "DATADOG_HOST_INTAKE=DD_API_KEY") return answer(0);
  const route = args.at(-1);
  if (route === "/auth/whoami") return answer(0, '{"event_head":"0"}\n');
  if (route === "/api/v2/events?after=0&limit=1000") return answer(0, '{"items":[],"next":null}\n');
  if (route === "/api/v2/asks?state=open&waiting_on=me&limit=200")
    return answer(0, '{"items":[],"total":0,"limit":200,"offset":0}\n');
  return answer(2, "", `Unexpected day-recovery broker command: ${JSON.stringify(args)}\n`);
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
  const input = () => (stdin instanceof Blob ? stdin.text() : (stdin ?? ""));
  let path = option("--path");
  let method = option("--method") ?? "GET";
  let body: string | undefined;
  switch (command) {
    case "api":
      if (method === "POST") body = await input();
      break;
    case "artifact":
      path = "/api/v1/projects/PROBE/artifacts";
      method = "POST";
      body = JSON.stringify({ name: option("--name"), content: option("--content") });
      break;
    case "comment":
      path = "/api/v1/issues/PROBE-9/comments";
      method = "POST";
      body = JSON.stringify({ body: await input() });
      break;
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
  const response = await fetch(env.DISPATCH_URL + path, {
    method,
    headers: key ? { "Idempotency-Key": key } : {},
    body,
    signal,
  });
  const text = await response.text();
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
  const result = (
    executable === "dispatch"
      ? dispatchReply(argv, options, abort.signal)
      : Promise.resolve(brokerReply(argv))
  ).catch((error: unknown) => answer(1, "", `${error}\n`));
  return {
    exited: result.then(({ code }) => code),
    stdout: outputStream(result.then(({ stdout }) => stdout)),
    stderr: outputStream(result.then(({ stderr }) => stderr)),
    kill: () => abort.abort(),
  };
}) as typeof Bun.spawn;
