import assert from "node:assert/strict";
import { mkdirSync, readFileSync } from "node:fs";
import {
  createServer,
  type IncomingMessage,
  request as requestTo,
  type Server,
  type ServerResponse,
} from "node:http";
import { createServer as createSecureServer } from "node:https";
import { type AddressInfo, connect, type Socket } from "node:net";
import { join } from "node:path";
import type { Rig } from "./host-records-host";
import type { Placement } from "./host-records-options";
import { command, driverAddress, type Json, record } from "./host-records-runtime";

const ANSWER = /^\/api\/v\d+\/(?:messages|comments)\/([^/]+)\/(?:reply|direct-replies)$/;
const ACCEPT =
  /^\/api\/v\d+\/(?:messages|comments)\/([^/]+)\/deliveries\/\d+\/(?:accept|state)$/;
const BEHIND_THE_PROXY = "dispatch.host-records.test";
const PROXY_REFUSAL = { "cipher-proxy-forwarded": "false", "cipher-proxy-code": "GRANT_ENDED" };

/** The last loopback address `127.0.0.<n>` that the stack lets Dispatch be reached by. */
const LAST_GATE_ADDRESS = 32;

/**
 * What the route does with a request of its host.
 * `holds`, `refuses` and `may-have-stored` concern the answer to a message alone, and the others every request.
 * `proxy-refuses` and `tunnel-refused` need a route that was opened as a proxy.
 */
export type DispatchState =
  | "open"
  | "holds"
  | "refuses"
  | "may-have-stored"
  | "silent"
  | "signed-out"
  | "unavailable"
  | "holds-accepts"
  | "answers-accepts-late"
  | "holds-pictures"
  | "proxy-refuses"
  | "tunnel-refused";

/** One time that the host sent the answer to a message. */
export interface AnswerTry {
  readonly at: number;
  readonly message: string;
  readonly sent: Json;
  readonly key?: string | undefined;
  /** What the route did with it, once it has done so. */
  end?: string;
}

export interface DispatchGateOptions {
  readonly target: string;
  /** The directory of the gate's evidence. */
  readonly dir: string;
  /** The address that the host reaches, and the port, or 0 for a free one. */
  readonly address: string;
  readonly port: number;
  /** Makes the host reach Dispatch over TLS through an HTTP proxy. */
  readonly asProxy?: boolean;
}

function say(
  answer: ServerResponse,
  status: number,
  code: string,
  error: string,
  headers: Readonly<Record<string, string>> = {}
): void {
  answer.writeHead(status, { "content-type": "application/json", ...headers });
  answer.end(JSON.stringify({ code, error }));
}

async function listening(server: Server, port: number, host: string): Promise<number> {
  const ready = Promise.withResolvers<void>();
  server.once("error", ready.reject);
  server.listen(port, host, ready.resolve);
  await ready.promise;
  server.unref();
  return (server.address() as AddressInfo).port;
}

/** One host's own HTTP route to the scratch Dispatch, which can refuse, lose, hold or not answer what the host sends. */
export class DispatchGate {
  readonly tries: AnswerTry[] = [];
  readonly acceptReads: { at: number; message: string; attempt: number; path: string; method: string; status?: number; answer?: Json; endedAt?: number }[] = [];
  readonly pictureReads: { at: number; path: string; releasedAt?: number; closedAt?: number }[] = [];
  holdsPicture(read: DispatchGate["pictureReads"][number]): boolean {
    return this.state === "holds-pictures" && read.releasedAt === undefined &&
      read.closedAt === undefined && !this.free.has(read.path);
  }
  /** Reads the whole answer to a take as it comes, so that it is known also while the route keeps it back. */
  private async wholeAnswer(
    response: IncomingMessage,
    read: DispatchGate["acceptReads"][number]
  ): Promise<Buffer> {
    const parts: Buffer[] = [];
    for await (const part of response) parts.push(part);
    const whole = Buffer.concat(parts);
    try { read.answer = JSON.parse(whole.toString("utf8")) as Json; }
    catch { read.answer = { unreadable: true }; }
    read.endedAt = Date.now();
    this.note({ kind: "own-picture-accept", ...read });
    return whole;
  }
  /** The messages whose turn the host asked for, in order. */
  readonly accepts: string[] = [];
  /** The pictures that the host asked for, in order. */
  readonly pictures: string[] = [];
  private readonly free = new Set<string>();
  private state: DispatchState = "open";
  private changed = Promise.withResolvers<void>();
  private readonly tunnels = new Set<Socket>();
  private readonly servers: Server[] = [];
  private address = "";
  /** The proxy's address and the PEM text of the certificate that the host has to trust. */
  proxy?: { readonly url: string; readonly ca: string };
  private readonly target: URL;
  private constructor(private readonly options: DispatchGateOptions) {
    this.target = new URL(options.target);
  }
  static async open(options: DispatchGateOptions): Promise<DispatchGate> {
    const gate = new DispatchGate(options);
    mkdirSync(options.dir, { recursive: true, mode: 0o700 });
    const take = (request: IncomingMessage, answer: ServerResponse): void =>
      void gate.take(request, answer);
    const outer = createServer(
      options.asProxy
        ? (_, answer) => say(answer, 405, "METHOD_NOT_ALLOWED", "this proxy opens tunnels only")
        : take
    );
    const port = await listening(outer, options.port, options.address);
    gate.servers.push(outer);
    gate.address = `http://${options.address}:${port}`;
    if (options.asProxy) await gate.openInside(outer, take);
    return gate;
  }
  /** The address of Dispatch that the host is given. */
  get url(): string {
    return this.proxy === undefined ? this.address : `https://${BEHIND_THE_PROXY}`;
  }
  /** Changes what the route does, also with the requests that it holds. */
  become(state: DispatchState): void {
    this.state = state;
    this.note({ state });
    this.changed.resolve();
    this.changed = Promise.withResolvers<void>();
    if (state === "tunnel-refused") for (const socket of this.tunnels) socket.destroy();
  }
  /** Answers for one picture while the state holds the others. */
  letGo(picture: string): void {
    this.free.add(picture);
    this.changed.resolve();
    this.changed = Promise.withResolvers<void>();
  }
  /** Each time that the host sent the answer to `message`, in order. */
  triesOf(message: string): AnswerTry[] {
    return this.tries.filter((each) => each.message === message);
  }
  close(): void {
    for (const socket of this.tunnels) socket.destroy();
    for (const server of this.servers) {
      server.closeAllConnections();
      server.close();
    }
  }
  private note(row: Json): void {
    record(join(this.options.dir, "dispatch-gate.jsonl"), { at: Date.now(), ...row });
  }
  private async openInside(
    outer: Server,
    take: (request: IncomingMessage, answer: ServerResponse) => void
  ): Promise<void> {
    const [key, ca] = [join(this.options.dir, "proxy-key.pem"), join(this.options.dir, "ca.pem")];
    await command([
      ...["openssl", "req", "-x509", "-nodes", "-days", "2", "-newkey", "ec"],
      ...["-pkeyopt", "ec_paramgen_curve:P-256", "-keyout", key, "-out", ca],
      ...["-subj", `/CN=${BEHIND_THE_PROXY}`, "-addext", `subjectAltName=DNS:${BEHIND_THE_PROXY}`],
    ]);
    const cert = readFileSync(ca, "utf8");
    const inside = createSecureServer({ key: readFileSync(key), cert }, take);
    const port = await listening(inside, 0, "127.0.0.1");
    this.servers.push(inside);
    this.proxy = { url: this.address, ca: cert };
    outer.on("connect", (request: IncomingMessage, near: Socket) => {
      const known = request.url === `${BEHIND_THE_PROXY}:443`;
      const refused = !known || this.state === "tunnel-refused";
      this.note({ connect: request.url, refused });
      near.on("error", () => near.destroy());
      if (refused) {
        const own = Object.entries(known ? PROXY_REFUSAL : {}).map(
          ([name, value]) => `${name}: ${value}\r\n`
        );
        near.end(
          `HTTP/1.1 403 Forbidden\r\n${own.join("")}Content-Length: 0\r\nConnection: close\r\n\r\n`
        );
        return;
      }
      const far = connect(port, "127.0.0.1", () => {
        near.write("HTTP/1.1 200 Connection Established\r\n\r\n");
        near.pipe(far).pipe(near);
      });
      this.tunnels.add(near);
      far.on("error", () => near.destroy());
      far.on("close", () => near.destroy());
      near.on("close", () => {
        this.tunnels.delete(near);
        far.destroy();
      });
    });
  }
  private async take(request: IncomingMessage, answer: ServerResponse): Promise<void> {
    const target = new URL(request.url ?? "/", this.target);
    const chunks: Buffer[] = [];
    try {
      for await (const chunk of request) chunks.push(chunk);
    } catch {
      return;
    }
    const body = Buffer.concat(chunks);
    const message = request.method === "POST" ? ANSWER.exec(target.pathname)?.[1] : undefined;
    const ownAccept = /^\/api\/v\d+\/(?:messages|comments)\/([^/]+)\/deliveries\/(\d+)\/(?:accept|state)$/.exec(target.pathname);
    const acceptRead: DispatchGate["acceptReads"][number] | undefined =
      ownAccept === null || request.method === "GET" ? undefined : {
        at: Date.now(), message: ownAccept[1]!, attempt: Number(ownAccept[2]),
        path: target.pathname, method: request.method ?? "",
      };
    if (acceptRead !== undefined) this.acceptReads.push(acceptRead);
    const asked = ACCEPT.exec(target.pathname)?.[1];
    if (asked !== undefined && request.method !== "GET") this.accepts.push(asked);
    while (asked !== undefined && this.state === "holds-accepts") await this.changed.promise;
    if (request.method === "GET" && target.pathname.includes("/artifacts/")) {
      this.pictures.push(target.pathname);
      const picture: DispatchGate["pictureReads"][number] = { at: Date.now(), path: target.pathname };
      this.pictureReads.push(picture);
      this.note({ kind: "own-picture-read", ...picture });
      answer.once("close", () => {
        picture.closedAt = Date.now();
        this.note({ kind: "own-picture-closed", ...picture });
      });
      while (this.state === "holds-pictures" && !this.free.has(target.pathname))
        await this.changed.promise;
      picture.releasedAt = Date.now();
      this.note({ kind: "own-picture-released", ...picture });
    }
    const sent: AnswerTry | undefined =
      message === undefined
        ? undefined
        : {
            at: Date.now(),
            message,
            sent: JSON.parse(body.toString("utf8")) as Json,
            key: [request.headers["idempotency-key"]].flat()[0],
          };
    if (sent !== undefined) this.tries.push(sent);
    while (sent !== undefined && this.state === "holds") await this.changed.promise;
    const { state } = this;
    const ended = (end: string): void => {
      if (sent === undefined) return;
      sent.end = end;
      this.note({ ...sent, met: state });
    };
    const [key] = [request.headers["idempotency-key"]].flat();
    const named = key === undefined ? undefined : { "idempotency-key": key };
    if (state === "silent") {
      await this.changed.promise;
      request.socket.destroy();
      return ended("not answered");
    }
    if (state === "signed-out") {
      say(answer, 401, "UNAUTHORIZED", "invalid bearer token");
      return ended("signed out");
    }
    if (state === "unavailable") {
      say(answer, 503, "UNAVAILABLE", "the proof's route to Dispatch is not available");
      return ended("not available");
    }
    if (state === "proxy-refuses") {
      say(
        answer,
        403,
        "GRANT_ENDED",
        "airlock: GRANT_ENDED: the grant of this session ended",
        PROXY_REFUSAL
      );
      return ended("refused by the proxy");
    }
    if (sent !== undefined && state === "refuses") {
      say(
        answer,
        403,
        "REPLY_FORBIDDEN",
        "the proof's route to Dispatch refuses this answer for good",
        named
      );
      return ended("refused");
    }
    const onward = requestTo(
      target,
      {
        method: request.method,
        headers: { ...request.headers, host: this.target.host, "content-length": body.length },
      },
      (response) => {
        const status = response.statusCode ?? 502;
        let taken: Promise<Buffer> | undefined;
        if (acceptRead !== undefined) {
          acceptRead.status = status;
          taken = this.wholeAnswer(response, acceptRead);
          taken.catch((error: unknown) =>
            this.note({ kind: "own-picture-accept-failed", ...acceptRead, error: String(error) })
          );
        }
        if (sent !== undefined && state === "may-have-stored" && status < 300) {
          response.resume();
          response.on("end", () => {
            say(answer, 409, "KEY_COMMITTED", "the write landed, but its answer was lost", named);
            ended(`stored with ${status}, and said only that it landed`);
          });
          return;
        }
        const passOn = (): void => {
          if (taken !== undefined) {
            void taken
              .then((whole) => {
                answer.writeHead(status, response.headers);
                answer.end(whole);
              })
              .catch(() => answer.destroy());
            return;
          }
          answer.writeHead(status, response.headers);
          response.pipe(answer);
          response.on("end", () => ended(`passed on, ${status}`));
        };
        if (asked !== undefined && state === "answers-accepts-late")
          void this.changed.promise.then(passOn);
        else passOn();
      }
    );
    onward.on("error", () => {
      request.socket.destroy();
      ended("Dispatch not reached");
    });
    onward.end(body);
  }
}

let opened = 1;

/** Opens a route of its own for one host of the run, where the host can reach it and Dispatch takes its calls. */
export async function openDispatchGate(
  rig: Rig,
  placement: Placement,
  dir: string,
  asProxy = false
): Promise<DispatchGate> {
  if (placement === "pod" || asProxy)
    return DispatchGate.open({
      target: rig.dispatch,
      dir,
      address: driverAddress(placement),
      port: 0,
      asProxy,
    });
  opened += 1;
  assert(opened <= LAST_GATE_ADDRESS, "The stack names no further address for a route to Dispatch");
  return DispatchGate.open({
    target: rig.dispatch,
    dir,
    address: `127.0.0.${opened}`,
    port: Number(new URL(rig.dispatch).port),
  });
}
