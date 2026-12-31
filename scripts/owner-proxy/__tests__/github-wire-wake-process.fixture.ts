export interface RelayedDispatchRequest {
  run: number;
  command: "api" | "comment";
  method: string;
  path: string;
  body?: unknown;
  key?: string;
  keyed: boolean;
}

async function dispatch(args: string[]) {
  const option = (name: string) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined);
  const [command] = args;
  let path: string | undefined;
  let method = "GET";
  let body: unknown;
  if (command === "api") {
    path = option("--path");
    method = option("--method") ?? "GET";
    if (method === "POST" && option("--body-file") === "-")
      body = JSON.parse(await Bun.stdin.text());
  } else if (command === "comment" && option("--body-file") === "-") {
    const issue = /^dispatch:\/\/(FIXTURE-\d+)$/.exec(option("--ref") ?? "")?.[1];
    if (issue) path = `/api/v1/issues/${issue}/comments`;
    method = "POST";
    body = await Bun.stdin.text();
  } else {
    throw new Error(`Unexpected fixture Dispatch command ${args.join(" ")}`);
  }
  const origin = process.env.GITHUB_WIRE_WAKE_ORIGIN ?? "";
  if (!path?.startsWith("/") || !/^http:\/\/127\.0\.0\.1:\d+$/.test(origin)) {
    throw new Error("The Dispatch fixture requires an API path and a loopback origin");
  }
  const relay: RelayedDispatchRequest = {
    run: Number(process.env.GITHUB_WIRE_WAKE_RUN),
    command,
    method,
    path,
    body,
    key: option("--idempotency-key"),
    keyed: args.includes("--keyed-outcome"),
  };
  const result = await fetch(`${origin}/dispatch`, {
    method: "POST",
    redirect: "error",
    body: JSON.stringify(relay),
  });
  console.log(await result.text());
  const cut = new URL(path, origin).searchParams.get("as_of");
  if (cut) console.error(`Left out at ${cut}: fixture reply used the requested cutoff`);
  if (!result.ok) {
    console.error(`dispatch: status: ${result.status}`);
    process.exitCode = 1;
  }
}

if (import.meta.main) {
  const [entry, ...args] = Bun.argv.slice(2);
  if (entry === "dispatch") await dispatch(args);
  else throw new Error(`Unexpected fixture executable ${entry}`);
}
