export const fixtureBrokerSelf = '{"grants":[],"pending_requests":[]}';

export interface RelayedDispatchRequest {
  run: number;
  command: "api" | "comment";
  method: string;
  path: string;
  body?: unknown;
  key?: string;
  keyed: boolean;
}

interface FixtureProcessResult {
  stdout: string;
  stderr: string;
  exitCode: number;
}

function output(result: Promise<FixtureProcessResult>, name: "stdout" | "stderr") {
  return new ReadableStream<Uint8Array>({
    async start(controller) {
      const text = (await result)[name];
      if (text) controller.enqueue(new TextEncoder().encode(text));
      controller.close();
    },
  });
}

export function runFixtureProcess(run: (signal: AbortSignal) => Promise<FixtureProcessResult>) {
  const abort = new AbortController();
  const result = run(abort.signal).catch((error: unknown) => ({
    stdout: "",
    stderr: String(error),
    exitCode: 1,
  }));
  return {
    stdin: undefined,
    stdout: output(result, "stdout"),
    stderr: output(result, "stderr"),
    exited: result.then(({ exitCode }) => exitCode),
    kill: () => abort.abort(),
  };
}

export async function relayDispatch(
  args: string[],
  stdin: () => Promise<string>,
  send: typeof fetch,
  signal?: AbortSignal,
  {
    origin = process.env.GITHUB_WIRE_WAKE_ORIGIN ?? "",
    run = Number(process.env.GITHUB_WIRE_WAKE_RUN),
  } = {}
) {
  const option = (name: string) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined);
  const [command] = args;
  let path: string | undefined;
  let method = "GET";
  let body: unknown;
  if (command === "api") {
    path = option("--path");
    method = option("--method") ?? "GET";
    if (method === "POST" && option("--body-file") === "-") body = JSON.parse(await stdin());
  } else if (command === "comment" && option("--body-file") === "-") {
    const issue = /^dispatch:\/\/(FIXTURE-\d+)$/.exec(option("--ref") ?? "")?.[1];
    if (issue) path = `/api/v1/issues/${issue}/comments`;
    method = "POST";
    body = await stdin();
  } else {
    throw new Error(`Unexpected fixture Dispatch command ${args.join(" ")}`);
  }
  if (!path?.startsWith("/") || !/^http:\/\/127\.0\.0\.1:\d+$/.test(origin)) {
    throw new Error("The Dispatch fixture requires an API path and a loopback origin");
  }
  const relay: RelayedDispatchRequest = {
    run,
    command,
    method,
    path,
    body,
    key: option("--idempotency-key"),
    keyed: args.includes("--keyed-outcome"),
  };
  const result = await send(`${origin}/dispatch`, {
    method: "POST",
    redirect: "error",
    body: JSON.stringify(relay),
    signal,
  });
  const cut = new URL(path, origin).searchParams.get("as_of");
  return {
    stdout: `${await result.text()}\n`,
    stderr:
      (cut ? `Left out at ${cut}: fixture reply used the requested cutoff\n` : "") +
      (result.ok ? "" : `dispatch: status: ${result.status}\n`),
    exitCode: result.ok ? 0 : 1,
  };
}

if (import.meta.main) {
  const [entry, ...args] = Bun.argv.slice(2);
  if (entry !== "dispatch") throw new Error(`Unexpected fixture executable ${entry}`);
  const { stdout, stderr, exitCode } = await relayDispatch(args, () => Bun.stdin.text(), fetch);
  process.stdout.write(stdout);
  process.stderr.write(stderr);
  process.exitCode = exitCode;
}
