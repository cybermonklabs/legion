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

export function installWakeProbeDispatchTransport(): void {
  const spawn = Bun.spawn;
  Bun.spawn = ((...args: unknown[]) => {
    const options = args[0] as DispatchSpawnOptions | undefined;
    if (options?.cmd?.[0] !== "dispatch" || options.cmd[1] !== "api") {
      return Reflect.apply(spawn, Bun, args);
    }
    const abort = new AbortController();
    const { stdin } = options;
    const result = dispatchApi(
      options.cmd.slice(1),
      (options.env ?? process.env).DISPATCH_URL,
      () => (stdin instanceof Blob ? stdin.text() : Promise.resolve("")),
      abort.signal
    );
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
