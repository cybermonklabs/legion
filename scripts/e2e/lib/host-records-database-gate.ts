import { type AddressInfo, connect, createServer, type Server, type Socket } from "node:net";

const TRANSACTION_ENDED = Buffer.from([0x5a, 0, 0, 0, 5, 0x49]);

function inOrder(parts: readonly Buffer[]): (chunk: Buffer) => boolean {
  let left = parts;
  let unread = Buffer.alloc(0);
  return (chunk) => {
    unread = Buffer.concat([unread, chunk]);
    for (let next = left[0]; next !== undefined; next = left[0]) {
      const at = unread.indexOf(next);
      if (at < 0) {
        unread = unread.subarray(Math.max(0, unread.length - next.length + 1));
        return false;
      }
      unread = unread.subarray(at + next.length);
      left = left.slice(1);
    }
    return true;
  };
}

/** A TCP route to PostgreSQL that can hold a client between two of its transactions. */
export class DatabaseGate {
  private readonly sockets = new Set<Socket>();
  private wanted?: Buffer;
  private readonly released = Promise.withResolvers<void>();
  /** When the gate began to hold its client, or nothing while it holds none. */
  heldAt?: number;
  private constructor(
    private readonly server: Server,
    readonly port: number
  ) {}
  /** Opens the route on every address of this machine, so that a pod can reach it. */
  static async open(target: URL): Promise<DatabaseGate> {
    const server = createServer();
    const listening = Promise.withResolvers<void>();
    server.once("error", listening.reject);
    server.listen(0, "0.0.0.0", listening.resolve);
    await listening.promise;
    const gate = new DatabaseGate(server, (server.address() as AddressInfo).port);
    server.on("connection", (near) =>
      gate.join(near, connect(Number(target.port || "5432"), target.hostname))
    );
    return gate;
  }
  /** Holds the next statement of the client that read `words`, once the transaction that read them has ended. */
  holdAfterReading(words: string): void {
    this.wanted = Buffer.from(words);
  }
  release(): void {
    this.wanted = undefined;
    this.released.resolve();
  }
  close(): void {
    this.release();
    for (const socket of this.sockets) socket.destroy();
    this.server.close();
  }
  private join(near: Socket, far: Socket): void {
    let hasRead: ((chunk: Buffer) => boolean) | undefined;
    let due = false;
    far.on("data", (chunk: Buffer) => {
      if (this.wanted !== undefined && !due) {
        hasRead ??= inOrder([this.wanted, TRANSACTION_ENDED]);
        due = hasRead(chunk);
      }
      near.write(chunk);
    });
    near.on("data", async (chunk) => {
      if (due && this.wanted !== undefined) {
        near.pause();
        this.heldAt ??= Date.now();
        await this.released.promise;
        near.resume();
      }
      far.write(chunk);
    });
    for (const socket of [near, far]) {
      this.sockets.add(socket);
      socket.on("error", () => {});
      socket.on("close", () => this.sockets.delete(socket));
    }
    near.on("close", () => far.destroy());
    far.on("close", () => near.end());
  }
}
