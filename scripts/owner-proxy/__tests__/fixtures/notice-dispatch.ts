export {};

const [command, ...args] = Bun.argv.slice(2);
const origin = new URL(process.env.NOTICE_FIXTURE_ORIGIN ?? "");
if (origin.hostname !== "127.0.0.1" || origin.protocol !== "http:")
  throw new Error("Use the local notice fixture");
const option = (name: string) => args[args.indexOf(name) + 1];

function request(path: string, init?: RequestInit) {
  if (!/^\/api\/v1\//.test(path)) throw new Error(`Unexpected fixture path ${path}`);
  const headers = new Headers(init?.headers);
  headers.set("x-fixture-session", process.env.OMP_SESSION_ID ?? "");
  return fetch(new URL(path, origin), { ...init, headers, redirect: "error" });
}

async function print(response: Response) {
  const text = await response.text();
  if (!response.ok) {
    console.error(`dispatch: status: ${response.status}\n${text}`);
    process.exitCode = 1;
  } else console.log(text);
}

async function printKeyed(response: Response, key: string) {
  if (response.headers.get("Idempotency-Key") === key) {
    if (response.status === 201) {
      const status = response.headers.get("Idempotency-Replayed") === "?1" ? "replayed" : "created";
      console.log(JSON.stringify({ status, receipt: await response.json() }));
      return;
    }
    const code = (
      await response
        .clone()
        .json()
        .catch(() => undefined)
    )?.code;
    if (response.status === 409 && (code === "KEY_COMMITTED" || code === "KEY_IN_FLIGHT")) {
      const status = code === "KEY_COMMITTED" ? "committed_no_receipt" : "in_flight";
      console.log(JSON.stringify({ status }));
      return;
    }
    const status = response.status;
    const refused =
      (status >= 400 && status < 500 && ![401, 408, 429].includes(status)) ||
      (status === 503 &&
        [
          "CHECK_STATES_UNSETTLED",
          "TRANSACTION_TIMEOUT",
          "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
        ].includes(code));
    if (refused && typeof code === "string" && code) {
      console.log(JSON.stringify({ status: "refused", code }));
      process.exitCode = 1;
      return;
    }
  }
  await print(response);
}

switch (command) {
  case "api": {
    const method = args.includes("--method") ? option("--method") : "GET";
    const key = args.includes("--idempotency-key") ? option("--idempotency-key") : undefined;
    const keyedOutcome = args.includes("--keyed-outcome");
    if (keyedOutcome && (!key || method !== "POST")) {
      throw new Error("A keyed outcome requires a keyed POST");
    }
    const response = await request(option("--path"), {
      method,
      body: method === "POST" ? await Bun.stdin.text() : undefined,
      headers: key ? { "Content-Type": "application/json", "Idempotency-Key": key } : undefined,
    });
    if (keyedOutcome && key) await printKeyed(response, key);
    else await print(response);
    break;
  }
  case "proxy": {
    const socket = option("--socket");
    const server = Bun.serve({
      unix: socket,
      async fetch(incoming) {
        const url = new URL(incoming.url);
        return request(`${url.pathname}${url.search}`, {
          method: incoming.method,
          headers: incoming.headers,
          body: incoming.method === "POST" ? await incoming.text() : undefined,
        });
      },
    });
    try {
      const child = Bun.spawn(args.slice(args.indexOf("--") + 1), {
        stdin: "inherit",
        stdout: "inherit",
        stderr: "inherit",
        env: { ...process.env, DISPATCH_PROXY_SOCKET: socket },
      });
      process.exitCode = await child.exited;
    } finally {
      server.stop(true);
    }
    break;
  }
  case "comment": {
    const issue = option("--ref").replace(/^dispatch:\/\//, "");
    const person = args.includes("--mention-person") ? option("--mention-person") : undefined;
    await print(
      await request(`/api/v1/issues/${issue}/comments`, {
        method: "POST",
        body: JSON.stringify({
          body: await Bun.stdin.text(),
          mentions: person ? [{ target: `person:${person}` }] : [],
        }),
      })
    );
    break;
  }
  default:
    throw new Error(`Unexpected notice fixture command ${command}`);
}
