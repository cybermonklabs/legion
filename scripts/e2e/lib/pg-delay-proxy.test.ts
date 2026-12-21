import { afterEach, expect, test } from "bun:test";
import { once } from "node:events";
import net, { type AddressInfo } from "node:net";
import { join } from "node:path";
import {
  holdForStatementCost,
  type PgDelayProxy,
  productionStatementMs,
  startPgDelayProxy,
} from "./pg-delay-proxy";

// Each row puts the proxy in front of an echo server of its own, so one round trip crosses the
// proxy twice, and times it on the real clock, which is the clock the hold is kept on.

/** A row's bound: a row takes about a second, and the command's row starts bun once. */
const rowBoundMs = 30_000;
const proxyModule = join(import.meta.dir, "pg-delay-proxy.ts");

const closers: (() => unknown)[] = [];
afterEach(async () => {
  for (const close of closers.splice(0)) await close();
});

/** An echo server on 127.0.0.1, on a port the kernel picks, which sends each chunk back as it
 *  arrives, and its port. */
async function echoServer(): Promise<number> {
  const sockets = new Set<net.Socket>();
  const server = net.createServer((socket) => {
    sockets.add(socket);
    socket.setNoDelay(true);
    socket.on("data", (chunk) => socket.write(chunk));
    socket.on("error", () => socket.destroy());
    socket.once("close", () => sockets.delete(socket));
  });
  const listening = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", () => listening.resolve());
  await listening.promise;
  closers.push(() => {
    for (const socket of sockets) socket.destroy();
    server.close();
  });
  return (server.address() as AddressInfo).port;
}

async function proxyTo(upstreamPort: number, holdMs: number): Promise<PgDelayProxy> {
  const proxy = await startPgDelayProxy({
    holdMs,
    port: 0,
    upstreamHost: "127.0.0.1",
    upstreamPort,
  });
  closers.push(() => proxy.close());
  return proxy;
}

async function connectTo(port: number): Promise<net.Socket> {
  const socket = net.connect({ host: "127.0.0.1", port });
  socket.setNoDelay(true);
  closers.push(() => socket.destroy());
  await once(socket, "connect");
  return socket;
}

/** Writes `payload` on `socket` and answers, once as many bytes have come back, how long that
 *  took in milliseconds and the bytes that came back. */
function roundTrip(
  socket: net.Socket,
  payload: Buffer
): Promise<{ readonly ms: number; readonly echoed: Buffer }> {
  const back = Promise.withResolvers<{ ms: number; echoed: Buffer }>();
  const chunks: Buffer[] = [];
  let length = 0;
  const started = performance.now();
  const take = (chunk: Buffer) => {
    chunks.push(chunk);
    length += chunk.length;
    if (length < payload.length) return;
    socket.off("data", take);
    socket.off("error", back.reject);
    back.resolve({ echoed: Buffer.concat(chunks), ms: performance.now() - started });
  };
  socket.on("data", take);
  socket.once("error", back.reject);
  socket.write(payload);
  return back.promise;
}

test(
  "one round trip through the proxy waits its hold each way, and brings back what was sent",
  async () => {
    const holdMs = 200;
    const echo = await echoServer();
    const statement = Buffer.from("select 1");
    const direct = await roundTrip(await connectTo(echo), statement);
    expect(direct.ms).toBeLessThan(holdMs);
    const socket = await connectTo((await proxyTo(echo, holdMs)).port);
    for (let trip = 1; trip <= 2; trip++) {
      const held = await roundTrip(socket, statement);
      expect(held.echoed.toString()).toBe("select 1");
      expect(held.ms).toBeGreaterThanOrEqual(2 * holdMs - 2);
      expect(held.ms).toBeLessThan(3 * holdMs);
    }
  },
  rowBoundMs
);

test(
  "a burst of chunks waits one hold each way, not one for each chunk, and keeps its bytes in order",
  async () => {
    const holdMs = 100;
    const socket = await connectTo((await proxyTo(await echoServer(), holdMs)).port);
    // A mebibyte crosses loopback in many chunks; a hold for each one in turn would take seconds.
    const payload = Buffer.alloc(1 << 20);
    for (let index = 0; index < payload.length; index++) payload[index] = index % 251;
    const held = await roundTrip(socket, payload);
    expect(held.echoed.equals(payload)).toBe(true);
    expect(held.ms).toBeGreaterThanOrEqual(2 * holdMs - 2);
    expect(held.ms).toBeLessThan(10 * holdMs);
  },
  rowBoundMs
);

test("the hold each way is half of what a production statement cost past this runner's own statement cost", () => {
  expect(holdForStatementCost(0.86)).toBeCloseTo(1.32, 10);
  expect(holdForStatementCost(productionStatementMs)).toBe(0);
  expect(holdForStatementCost(5)).toBe(0);
  for (const refused of [0, -1, Number.NaN, Number.POSITIVE_INFINITY]) {
    expect(() => holdForStatementCost(refused)).toThrow("a statement's cost must be a positive");
  }
});

test(
  "a statement through the proxy, held for what this runner's own cost calls for, costs about what one cost production",
  async () => {
    const echo = await echoServer();
    const statement = Buffer.from("select 1");
    const meanMs = async (socket: net.Socket) => {
      // The first trips of a socket pay for its warm-up, which no statement of a pool does.
      for (let trip = 0; trip < 5; trip++) await roundTrip(socket, statement);
      let total = 0;
      for (let trip = 0; trip < 50; trip++) total += (await roundTrip(socket, statement)).ms;
      return total / 50;
    };
    const own = await meanMs(await connectTo(echo));
    const held = await meanMs(
      await connectTo((await proxyTo(echo, holdForStatementCost(own))).port)
    );
    // A chunk never leaves early, and each way may wait up to a whole millisecond late.
    expect(held).toBeGreaterThanOrEqual(productionStatementMs - 0.5);
    expect(held).toBeLessThan(2 * productionStatementMs);
  },
  rowBoundMs
);

test(
  "the proxy refuses a hold or a port it cannot use, and its command proxies as its settings say or exits 2 naming the one it lacks",
  async () => {
    const echo = await echoServer();
    const options = { holdMs: 1, port: 0, upstreamHost: "127.0.0.1", upstreamPort: echo };
    for (const refused of [
      { ...options, holdMs: -1 },
      { ...options, holdMs: Number.NaN },
      { ...options, upstreamPort: 0 },
      { ...options, port: 70_000 },
      { ...options, upstreamHost: "" },
    ]) {
      await expect(startPgDelayProxy(refused)).rejects.toThrow();
    }

    const settings = {
      PATH: process.env.PATH ?? "",
      PG_DELAY_PROXY_HOLD_MS: "50",
      PG_DELAY_PROXY_PORT: "0",
      PG_DELAY_PROXY_UPSTREAM_HOST: "127.0.0.1",
      PG_DELAY_PROXY_UPSTREAM_PORT: String(echo),
    };
    const { PG_DELAY_PROXY_HOLD_MS: _hold, ...unheld } = settings;
    const bare = Bun.spawn([process.execPath, proxyModule], {
      env: unheld,
      stderr: "pipe",
      stdout: "pipe",
    });
    const [code, stderr] = await Promise.all([bare.exited, new Response(bare.stderr).text()]);
    expect(code).toBe(2);
    expect(stderr).toContain("pg-delay-proxy: PG_DELAY_PROXY_HOLD_MS is unset");

    const command = Bun.spawn([process.execPath, proxyModule], {
      env: settings,
      stderr: "pipe",
      stdout: "pipe",
    });
    closers.push(async () => {
      command.kill();
      await command.exited;
    });
    const reader = command.stdout.getReader();
    const listening = new RegExp(
      `pg delay proxy on 127\\.0\\.0\\.1:(\\d+) -> 127\\.0\\.0\\.1:${echo}, holding each chunk 50 ms each way\\n`
    );
    let printed = "";
    let port: number | undefined;
    while (port === undefined) {
      const { done, value } = await reader.read();
      if (done) throw new Error(`the proxy's command ended before it listened: ${printed}`);
      printed += new TextDecoder().decode(value);
      const match = listening.exec(printed);
      if (match !== null) port = Number(match[1]);
    }
    reader.releaseLock();
    const held = await roundTrip(await connectTo(port), Buffer.from("select 1"));
    expect(held.echoed.toString()).toBe("select 1");
    expect(held.ms).toBeGreaterThanOrEqual(2 * 50 - 2);
  },
  rowBoundMs
);
