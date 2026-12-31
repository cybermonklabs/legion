import { createServer, type IncomingMessage, request as requestTo, type Server } from "node:http";
import { type AddressInfo, connect, type Socket } from "node:net";
import { join } from "node:path";
import { type Json, record } from "./host-records-runtime";

const UNSUBSCRIBE = "/v1/interests/unsubscribe";
export const REFUSED_WITH = "host-records refuses to end this follow";

/** A route to the listener that can refuse to end a follow, as a listener does that does not take the request. */
export class ListenerGate {
  isRefusing = false;
  /** The topics of each request to end a follow that was refused. */
  private readonly refused: string[][] = [];
  private readonly sockets = new Set<Socket>();
  private constructor(
    private readonly server: Server,
    private readonly target: URL,
    private readonly file: string
  ) {}
  static async open(listener: string, dir: string): Promise<ListenerGate> {
    const server = createServer();
    const gate = new ListenerGate(server, new URL(listener), join(dir, "listener-gate.jsonl"));
    server.on("request", (request, answer) => {
      const { pathname } = new URL(request.url ?? "/", gate.target);
      if (gate.isRefusing && request.method === "POST" && pathname === UNSUBSCRIBE) {
        const parts: Buffer[] = [];
        request.on("data", (part: Buffer) => parts.push(part));
        request.on("end", () => {
          const topics = (JSON.parse(Buffer.concat(parts).toString("utf8")) as Json).topics ?? [];
          gate.refused.push(topics as string[]);
          gate.note({ refused: pathname, topics });
          answer.writeHead(400, { "content-type": "application/json" });
          answer.end(JSON.stringify({ error: REFUSED_WITH }));
        });
        return;
      }
      const onward = requestTo(
        { ...gate.address(), method: request.method, path: request.url, headers: gate.headers(request) },
        (response) => {
          if (pathname === UNSUBSCRIBE) gate.note({ passed: pathname, status: response.statusCode });
          answer.writeHead(response.statusCode ?? 502, response.headers);
          response.pipe(answer);
        }
      );
      onward.on("error", () => answer.destroy());
      answer.on("close", () => onward.destroy());
      request.pipe(onward);
    });
    server.on("upgrade", (request: IncomingMessage, near: Socket, head: Buffer) => {
      const { host, port } = gate.address();
      const far = connect(port, host, () => {
        const lines = Object.entries(gate.headers(request)).flatMap(([name, value]) =>
          [value ?? []].flat().map((each) => `${name}: ${each}\r\n`)
        );
        far.write(`${request.method} ${request.url} HTTP/1.1\r\n${lines.join("")}\r\n`);
        far.write(head);
        near.pipe(far).pipe(near);
      });
      for (const [one, other] of [[near, far], [far, near]] as const) {
        gate.sockets.add(one);
        one.on("error", () => one.destroy());
        one.on("close", () => {
          gate.sockets.delete(one);
          other.destroy();
        });
      }
    });
    const ready = Promise.withResolvers<void>();
    server.once("error", ready.reject);
    server.listen(0, "127.0.0.1", ready.resolve);
    await ready.promise;
    return gate;
  }
  /** How many refused requests named one of these topics. */
  refusals(topics: readonly string[]): number {
    return this.refused.filter((each) => each.some((topic) => topics.includes(topic))).length;
  }
  get url(): string {
    return `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
  }
  close(): void {
    for (const socket of this.sockets) socket.destroy();
    this.server.closeAllConnections();
    this.server.close();
  }
  private address(): { host: string; port: number } {
    return { host: this.target.hostname, port: Number(this.target.port || 80) };
  }
  private headers(request: IncomingMessage): IncomingMessage["headers"] {
    return { ...request.headers, host: this.target.host };
  }
  private note(row: Json): void {
    record(this.file, { at: Date.now(), ...row });
  }
}
