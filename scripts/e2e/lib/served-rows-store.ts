// The session store's faults: a TCP proxy between every bridge's journal store and the run's
// PostgreSQL, which the bridges reach through the DSN file the proxy's address is written into.
// `pass` forwards both ways; `down` closes every open connection and every new one at once, as a
// stopped server's host refuses; `stall` keeps each connection open and forwards nothing either
// way, as a blocked server does, until the proxy passes again and sends on what it kept. The
// journal store bounds each of its calls (ompsessions.journalCallTimeout), so a stall longer than
// that bound fails the call that waits on it.
import { appendFileSync, writeFileSync } from "node:fs";
import { createConnection, createServer, type Server, type Socket } from "node:net";
import { pgUrl } from "./served-rows-stack";

export type StoreMode = "pass" | "down" | "stall";

interface Pair {
  client: Socket;
  server: Socket | undefined;
  // What either side sent while the proxy stalled, kept in order.
  toServer: Buffer[];
  toClient: Buffer[];
}

export class StoreProxy {
  private server: Server | undefined;
  private readonly pairs = new Set<Pair>();
  private current: StoreMode = "pass";
  port = 0;

  constructor(
    private readonly upstreamHost: string,
    private readonly upstreamPort: number,
    private readonly log: string
  ) {}

  get mode(): StoreMode {
    return this.current;
  }

  async start(): Promise<void> {
    const server = createServer((client) => this.accept(client));
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    server.once("error", reject);
    server.listen(0, "127.0.0.1", () => resolve());
    await promise;
    this.server = server;
    const address = server.address();
    if (address === null || typeof address === "string")
      throw new Error("the store proxy has no port");
    this.port = address.port;
  }

  stop(): void {
    for (const pair of this.pairs) this.close(pair);
    this.server?.close();
  }

  /** Writes a DSN file naming the proxy in place of `dsn`'s host and port, for a bridge to read. */
  writeDsnFile(dsn: string, path: string): void {
    const url = pgUrl(dsn);
    url.hostname = "127.0.0.1";
    url.port = String(this.port);
    writeFileSync(path, `${url.toString()}\n`, { mode: 0o600 });
  }

  set(mode: StoreMode): void {
    const was = this.current;
    this.current = mode;
    appendFileSync(
      this.log,
      `${JSON.stringify({ at: Date.now(), kind: "store-mode", mode, was, open: this.pairs.size })}\n`
    );
    if (mode === "down") for (const pair of this.pairs) this.close(pair);
    if (mode === "pass")
      for (const pair of this.pairs) {
        if (pair.server === undefined) this.dial(pair);
        else this.flush(pair);
      }
  }

  private accept(client: Socket): void {
    if (this.current === "down") {
      client.destroy();
      return;
    }
    const pair: Pair = { client, server: undefined, toServer: [], toClient: [] };
    this.pairs.add(pair);
    client.on("data", (chunk: Buffer) => {
      if (this.current === "pass" && pair.server && pair.toServer.length === 0)
        pair.server.write(chunk);
      else pair.toServer.push(chunk);
    });
    client.on("error", () => this.close(pair));
    client.on("close", () => this.close(pair));
    if (this.current === "pass") this.dial(pair);
  }

  private dial(pair: Pair): void {
    const server = createConnection({ host: this.upstreamHost, port: this.upstreamPort });
    pair.server = server;
    server.on("connect", () => this.flush(pair));
    server.on("data", (chunk: Buffer) => {
      if (this.current === "pass" && pair.toClient.length === 0) pair.client.write(chunk);
      else pair.toClient.push(chunk);
    });
    server.on("error", () => this.close(pair));
    server.on("close", () => this.close(pair));
  }

  private flush(pair: Pair): void {
    if (this.current !== "pass" || pair.server === undefined || pair.server.connecting) return;
    for (const chunk of pair.toServer.splice(0)) pair.server.write(chunk);
    for (const chunk of pair.toClient.splice(0)) pair.client.write(chunk);
  }

  private close(pair: Pair): void {
    if (!this.pairs.delete(pair)) return;
    pair.client.destroy();
    pair.server?.destroy();
  }
}
