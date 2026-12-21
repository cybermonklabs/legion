// A TCP proxy that holds each chunk it relays for a set time, in each direction: the database
// delay results-many-heads.sh puts between envoy-dispatch and its PostgreSQL in the cold-read
// cells (scripts/e2e/docs/results-many-heads.md, "The cold-read cells"), so a statement costs about
// what one cost production. A chunk leaves its hold after it arrived, in the order the chunks
// arrived, so a burst of chunks waits one hold and not one each: the proxy adds latency and bounds
// no bandwidth. It reads nothing of the protocol it carries.
//
//   PG_DELAY_PROXY_PORT=<port, 0 for one the kernel picks> PG_DELAY_PROXY_HOLD_MS=<ms> \
//     PG_DELAY_PROXY_UPSTREAM_HOST=<host> PG_DELAY_PROXY_UPSTREAM_PORT=<port> \
//     bun scripts/e2e/lib/pg-delay-proxy.ts
//
// It listens on 127.0.0.1 and prints `pg delay proxy on 127.0.0.1:<port> -> <host>:<port>, holding
// each chunk <ms> ms each way` once it listens. A setting it cannot read exits 2.
import net, { type AddressInfo } from "node:net";

/** What one statement cost production on 2026-12-21: 29,902 ms over 8,532 statements. */
export const productionStatementMs = 3.5;

/** The hold, each way, that brings a statement this runner runs in `statementMs` to
 *  productionStatementMs: half the difference, since a statement's round trip crosses the proxy
 *  twice; none where the runner is already that slow. A cost that is no positive number throws. */
export function holdForStatementCost(statementMs: number): number {
  if (!Number.isFinite(statementMs) || statementMs <= 0) {
    throw new Error(
      `a statement's cost must be a positive number of milliseconds, not ${statementMs}`
    );
  }
  return Math.max(0, (productionStatementMs - statementMs) / 2);
}

export interface PgDelayProxyOptions {
  /** The port to listen on, on 127.0.0.1; 0 lets the kernel pick one. */
  readonly port: number;
  readonly upstreamHost: string;
  readonly upstreamPort: number;
  /** How long each chunk waits, in milliseconds, before the proxy sends it on. */
  readonly holdMs: number;
}

export interface PgDelayProxy {
  /** The port the proxy listens on. */
  readonly port: number;
  /** Stops listening and drops every connection the proxy holds. */
  close(): Promise<void>;
}

/** Starts the proxy and answers once it listens. A port that is no port, or a hold that is no
 *  number of milliseconds from 0, throws. */
export async function startPgDelayProxy(options: PgDelayProxyOptions): Promise<PgDelayProxy> {
  const { holdMs, port, upstreamHost, upstreamPort } = options;
  if (!Number.isFinite(holdMs) || holdMs < 0) {
    throw new Error(`the hold must be a number of milliseconds from 0, not ${holdMs}`);
  }
  const ports = [port, upstreamPort].every(
    (each) => Number.isInteger(each) && each >= 0 && each <= 65_535
  );
  if (!ports || upstreamPort === 0 || upstreamHost === "") {
    throw new Error(`no proxy from port ${port} to ${upstreamHost}:${upstreamPort}`);
  }
  const sockets = new Set<net.Socket>();
  const keep = (socket: net.Socket) => {
    // Nagle's algorithm would hold a statement's small chunks for an acknowledgement on top of the
    // hold, as long as the peer's delayed acknowledgement.
    socket.setNoDelay(true);
    sockets.add(socket);
    socket.once("close", () => sockets.delete(socket));
  };
  // Half-open sockets, so an end reaches the other side only after the chunks before it have.
  const server = net.createServer({ allowHalfOpen: true }, (client) => {
    const upstream = net.connect({ allowHalfOpen: true, host: upstreamHost, port: upstreamPort });
    keep(client);
    keep(upstream);
    const drop = () => {
      client.destroy();
      upstream.destroy();
    };
    client.on("error", drop);
    upstream.on("error", drop);
    relay(client, upstream, holdMs);
    relay(upstream, client, holdMs);
  });
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(port, "127.0.0.1", () => listening.resolve());
  await listening.promise;
  return {
    close: () => {
      const closed = Promise.withResolvers<void>();
      server.close(() => closed.resolve());
      for (const socket of sockets) socket.destroy();
      return closed.promise;
    },
    port: (server.address() as AddressInfo).port,
  };
}

/** Sends each chunk `from` gives on to `to` `holdMs` after it arrived, in the order they arrived,
 *  and ends `to` once `from` has ended and every chunk before that end is sent. A chunk never
 *  leaves early. A timer fires on whole milliseconds at best, so a chunk a timer reached early
 *  waits a whole millisecond more and leaves up to that late: the cold-read cells judge the cost a
 *  statement then has, never the hold. */
function relay(from: net.Socket, to: net.Socket, holdMs: number): void {
  const queue: { readonly due: number; readonly chunk: Buffer | null }[] = [];
  let scheduled = false;
  const send = () => {
    scheduled = false;
    const now = performance.now();
    for (let next = queue[0]; next !== undefined && next.due <= now; next = queue[0]) {
      queue.shift();
      if (next.chunk === null) to.end();
      else to.write(next.chunk);
    }
    const waiting = queue[0];
    if (waiting !== undefined) {
      scheduled = true;
      setTimeout(send, Math.max(1, Math.ceil(waiting.due - now)));
    }
  };
  const hold = (chunk: Buffer | null) => {
    queue.push({ chunk, due: performance.now() + holdMs });
    if (!scheduled) {
      scheduled = true;
      setTimeout(send, holdMs);
    }
  };
  from.on("data", (chunk: Buffer) => hold(chunk));
  from.on("end", () => hold(null));
}

/** The number the environment variable `name` holds, which an unset or empty one is not. */
function numberSetting(name: string): number {
  const value = process.env[name]?.trim() ?? "";
  if (value === "") throw new Error(`${name} is unset`);
  return Number(value);
}

if (import.meta.main) {
  const usage =
    "usage: PG_DELAY_PROXY_PORT=<port> PG_DELAY_PROXY_HOLD_MS=<ms> PG_DELAY_PROXY_UPSTREAM_HOST=<host> PG_DELAY_PROXY_UPSTREAM_PORT=<port> bun pg-delay-proxy.ts";
  try {
    const options = {
      holdMs: numberSetting("PG_DELAY_PROXY_HOLD_MS"),
      port: numberSetting("PG_DELAY_PROXY_PORT"),
      upstreamHost: process.env.PG_DELAY_PROXY_UPSTREAM_HOST ?? "",
      upstreamPort: numberSetting("PG_DELAY_PROXY_UPSTREAM_PORT"),
    };
    const proxy = await startPgDelayProxy(options);
    console.log(
      `pg delay proxy on 127.0.0.1:${proxy.port} -> ${options.upstreamHost}:${options.upstreamPort}, holding each chunk ${options.holdMs} ms each way`
    );
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    process.stderr.write(`pg-delay-proxy: ${message}\n${usage}\n`);
    process.exit(2);
  }
}
