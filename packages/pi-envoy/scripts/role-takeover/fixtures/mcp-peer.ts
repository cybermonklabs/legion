// Replies match requests in order. A reply's gate file holds its response until the test creates it.
// ignoreTerm keeps the peer waiting on stdin after TERM to exercise the driver's shutdown bound, and
// has it record what a test reads after the driver has ended it: peer.term when TERM arrives;
// peer.alive a second later, holding what driver.stderr (the driver's standard error, which the
// test writes into this directory) held then; and peer.exit if it ends any way but by a kill.
import { appendFileSync, existsSync, readFileSync, watch, writeFileSync } from "node:fs";

interface Reply {
  readonly method: string;
  readonly jsonrpc?: string;
  readonly name?: string;
  readonly result?: unknown;
  readonly error?: unknown;
  readonly gate?: string;
  readonly ignoreTerm?: boolean;
}

const replies = JSON.parse(readFileSync("replies.json", "utf8")) as Reply[];
writeFileSync("peer.pid", String(process.pid));
let initialized = false;
let index = 0;
for await (const line of console) {
  const request = JSON.parse(line) as {
    readonly id?: number;
    readonly method: string;
    readonly params?: { readonly name?: string };
  };
  if (request.method === "notifications/initialized") {
    initialized = true;
    continue;
  }
  appendFileSync("requests.jsonl", `${line}\n`);
  const reply = replies[index++];
  if (
    reply === undefined ||
    reply.method !== request.method ||
    reply.name !== request.params?.name ||
    (request.method === "tools/call" && !initialized)
  ) {
    throw new Error(`unexpected MCP request: ${line}`);
  }
  if (reply.ignoreTerm === true) {
    process.on("SIGTERM", () => {
      writeFileSync("peer.term", "");
      // Inside the driver's 10 s allowance: a peer still running a second after TERM was given time
      // before the kill, and driver.stderr then holds what the driver reported before it.
      setTimeout(() => writeFileSync("peer.alive", readFileSync("driver.stderr")), 1_000);
    });
    process.on("exit", () => writeFileSync("peer.exit", "exited\n"));
    for (const signal of ["SIGINT", "SIGHUP", "SIGQUIT"] as const) {
      process.on(signal, () => process.exit(1));
    }
  }
  if (reply.gate !== undefined) {
    const gate = reply.gate;
    const opened = Promise.withResolvers<void>();
    const events = watch(".", () => {
      if (existsSync(gate)) opened.resolve();
    });
    try {
      if (!existsSync(gate)) await opened.promise;
    } finally {
      events.close();
    }
  }
  process.stdout.write(
    `${JSON.stringify({
      jsonrpc: reply.jsonrpc ?? "2.0",
      id: request.id,
      ...(reply.error === undefined ? { result: reply.result } : { error: reply.error }),
    })}\n`
  );
}
