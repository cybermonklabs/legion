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

switch (command) {
  case "api": {
    const method = args.includes("--method") ? option("--method") : "GET";
    await print(
      await request(option("--path"), {
        method,
        body: method === "POST" ? await Bun.stdin.text() : undefined,
      })
    );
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
    await print(
      await request(`/api/v1/issues/${issue}/comments`, {
        method: "POST",
        body: JSON.stringify({
          body: await Bun.stdin.text(),
          mentions: [{ target: `person:${option("--mention-person")}` }],
        }),
      })
    );
    break;
  }
  case "role": {
    const role = args[0];
    if (!role || args.length !== 1) throw new Error("Supply the fixture role name");
    await print(await request(`/api/v1/fixture/role?${new URLSearchParams({ name: role })}`));
    break;
  }
  case "send":
    await print(
      await request("/api/v1/fixture/session", {
        method: "POST",
        body: JSON.stringify({ to: args.at(-1), body: await Bun.stdin.text() }),
      })
    );
    break;
  default:
    throw new Error(`Unexpected notice fixture command ${command}`);
}
