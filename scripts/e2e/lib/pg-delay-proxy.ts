import net, { type AddressInfo } from "node:net";

export const productionStatementMs = 3.5;

export function holdForStatementCost(statementMs: number): number {
  if (!Number.isFinite(statementMs) || statementMs <= 0) {
    throw new Error(
      `a statement's cost must be a positive number of milliseconds, not ${statementMs}`
    );
  }
  return Math.max(0, (productionStatementMs - statementMs) / 2);
}

export interface PgDelayProxyOptions {
  readonly port: number;
  readonly upstreamHost: string;
  readonly upstreamPort: number;
  readonly holdMs: number;
}

export interface PgDelayProxy {
  readonly port: number;
  close(): Promise<void>;
}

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
    socket.setNoDelay(true);
    sockets.add(socket);
    socket.once("close", () => sockets.delete(socket));
  };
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
