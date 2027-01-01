import { createServer, type IncomingMessage, request as requestTo, type Server, type ServerResponse } from "node:http";
import { type AddressInfo, connect, type Socket } from "node:net";
import { join } from "node:path";
import { type Json, record } from "./host-records-runtime";

const UNSUBSCRIBE = "/v1/interests/unsubscribe";
const SET_ROLE = "/v1/roles/set";
export const SUBSCRIBE = "/v1/interests/subscribe";
export const REFUSED_WITH = "host-records refuses to end this follow";
export const REFUSED_ROLE_WITH = "host-records allows this session no such role";

/** A request that takes a role or gives one back, with the listener's status once it has answered. */
export interface RoleCall {
  readonly at: number;
  readonly path: string;
  readonly role?: string;
  readonly session?: string;
  readonly topics: readonly string[];
  /** Whether the route kept it, or its answer, from the other side. */
  held?: "request" | "answer";
  status?: number;
  answeredAt?: number;
}

interface Hold {
  readonly path: string;
  readonly keeps: "request" | "answer";
  readonly letGo: ReturnType<typeof Promise.withResolvers<"passes" | "dropped">>;
}

/** A route to the listener that can refuse to end a follow, as a listener does that does not take the request. */
export class ListenerGate {
  isRefusing = false;
  /** The role whose claim the route refuses, as a listener does that does not allow it to this session. */
  refusedRole: string | undefined;
  readonly roleCalls: RoleCall[] = [];
  /** While it is set, a registration that names this topic gets a 503. */
  unavailableFor: string | undefined;
  /** How many registrations got one. */
  unavailable = 0;
  private held?: Hold;
  /** The topics of each request to end a follow that was refused. */
  private readonly refused: string[][] = [];
  private readonly sockets = new Set<Socket>();
  private constructor(
    private readonly server: Server,
    private readonly target: URL,
    private readonly file: string
  ) {}
  /** Codex reaches a listener only at the addresses and the port that the stack names. */
  static async open(
    listener: string,
    dir: string,
    { host, port } = { host: "127.0.0.1", port: 0 }
  ): Promise<ListenerGate> {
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
      if (request.method === "POST" && ([UNSUBSCRIBE, SET_ROLE].some((path) => pathname.startsWith(path)) || (pathname === SUBSCRIBE && (gate.held?.path === SUBSCRIBE || gate.unavailableFor !== undefined)))) {
        void gate.takeRoleCall(request, answer, pathname).catch(() => answer.destroy());
        return;
      }
      const onward = requestTo(
        { ...gate.address(), method: request.method, path: request.url, headers: gate.headers(request) },
        (response) => {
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
    server.listen(port, host, ready.resolve);
    await ready.promise;
    return gate;
  }
  /** How many refused requests named one of these topics. */
  refusals(topics: readonly string[]): number {
    return this.refused.filter((each) => each.some((topic) => topics.includes(topic))).length;
  }
  get url(): string {
    const { address, port } = this.server.address() as AddressInfo;
    return `http://${address}:${port}`;
  }
  /** Keeps each request to `path`, or the listener's answer to it, until `drop` or `letGo`. */
  hold(path: "takes" | "gives-back" | "follows", keeps: Hold["keeps"] = "request"): void {
    this.held = { path: { takes: SET_ROLE, "gives-back": UNSUBSCRIBE, follows: SUBSCRIBE }[path], keeps, letGo: Promise.withResolvers() };
  }
  letGo(): void {
    this.held?.letGo.resolve("passes");
    this.held = undefined;
  }
  /** Ends what is held, and gives no held request to the listener: the process that sent it is dead. */
  drop(): void {
    this.held?.letGo.resolve("dropped");
    this.held = undefined;
  }
  private async takeRoleCall(request: IncomingMessage, answer: ServerResponse, path: string): Promise<void> {
    const parts: Buffer[] = [];
    for await (const part of request) parts.push(Buffer.from(part));
    const body = Buffer.concat(parts);
    const { role, topics, session_id: session } = JSON.parse(body.toString("utf8")) as Json;
    const call: RoleCall = { at: Date.now(), path, role, session, topics: (topics ?? []) as string[] };
    this.roleCalls.push(call);
    if (path.startsWith(SET_ROLE) && this.refusedRole !== undefined && [this.refusedRole, `_.${this.refusedRole}`].includes(role)) {
      call.status = 403;
      this.note({ ...call, isRefusedHere: true });
      answer.writeHead(403, { "content-type": "application/json" });
      answer.end(JSON.stringify({ error: REFUSED_ROLE_WITH }));
      return;
    }
    if (path === SUBSCRIBE && this.unavailableFor !== undefined && call.topics.includes(this.unavailableFor)) {
      this.unavailable += 1;
      call.status = 503;
      this.note({ ...call, isRefusedHere: true });
      answer.writeHead(503, { "content-type": "application/json" });
      answer.end(JSON.stringify({ error: "host-records has no listener for this follow" }));
      return;
    }
    const hold = this.held !== undefined && path.startsWith(this.held.path) ? this.held : undefined;
    if (hold?.keeps === "request") {
      call.held = "request";
      let hasLeft = false;
      answer.once("close", () => {
        hasLeft = true;
      });
      // A registration whose client has given up would name topics that have ended since.
      if ((await hold.letGo.promise) === "dropped" || (path === SUBSCRIBE && hasLeft)) {
        this.note({ ...call });
        answer.destroy();
        return;
      }
    }
    const response = await new Promise<IncomingMessage>((resolve, reject) => {
      const onward = requestTo(
        {
          ...this.address(),
          method: request.method,
          path: request.url,
          headers: { ...this.headers(request), "content-length": body.length },
        },
        resolve
      );
      onward.on("error", reject);
      onward.end(body);
    });
    const said: Buffer[] = [];
    for await (const part of response) said.push(Buffer.from(part));
    call.status = response.statusCode;
    call.answeredAt = Date.now();
    if (hold?.keeps === "answer") {
      call.held = "answer";
      await hold.letGo.promise;
    }
    this.note({ ...call });
    if (answer.destroyed) return;
    const headers = { ...response.headers };
    delete headers["transfer-encoding"];
    answer.writeHead(response.statusCode ?? 502, { ...headers, "content-length": Buffer.concat(said).length });
    answer.end(Buffer.concat(said));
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
