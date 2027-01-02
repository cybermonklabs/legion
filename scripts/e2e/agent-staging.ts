#!/usr/bin/env bun
import { Database } from "bun:sqlite";
import { generateKeyPairSync } from "node:crypto";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import * as http from "node:http";
import * as net from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Transform } from "node:stream";
import { parseArgs } from "node:util";
import { gunzipSync, gzipSync } from "node:zlib";

const usage = `agent-staging.ts: faults in the network of a staging deployment of Legion, and readings of its agents

  agent-staging.ts serve
      the pass-through: a pod in front of the services that AGENT_STAGING_DOORS names
  agent-staging.ts on ISSUE DOOR ACTION [--from pod|daemon] [--match 'METHOD PATH-REGEX']
                   [--body REGEX] [--answer REGEX] [--times N] [--instead NOBODY-1]
  agent-staging.ts off ISSUE [DOOR|ACTION]
  agent-staging.ts met ISSUE
  agent-staging.ts do ISSUE kill agent|envoy-agent|launcher [ROLE]
  agent-staging.ts do ISSUE end-pod|lose-pod|lose-saved
  agent-staging.ts do ISSUE pause-pod
  agent-staging.ts do ISSUE copy-saved agent|daemon
  agent-staging.ts do ISSUE say TEXT [ROLE]
  agent-staging.ts do ISSUE daemon stop|start|restart|pause|resume
  agent-staging.ts do ISSUE restart CLAIM N
  agent-staging.ts read ISSUE work|pod|agents|conversation|saved|sent|published|log|setting [ROLE]
  agent-staging.ts read ISSUE starts|reports|daemon
  agent-staging.ts read ISSUE daemon-pods|pods|claims
  agent-staging.ts read ISSUE records CLAIM
  agent-staging.ts read ISSUE commit SHA
  agent-staging.ts project roles [set [ROLE...] [--lose ISSUE]|immovable ROLE...]
  agent-staging.ts --self-test

scripts/e2e/docs/agent-staging.md says what each word does and what it prints.`;

const passThrough = "app=agent-staging";
const switchPort = 8780;
const largestBody = 32 << 20;
const longestFault = 3 * 60 * 60 * 1000;
const mostKept = 20_000;
const nobody = "NOBODY-1";
const positionRead = /-probe(-leader)?$/;
const stateDir = "/legion/scratch/state";
const repositories = ["/legion/repos", "/legion/workspaces"];
const configDir = "/etc/legion-config";
const configKey = "legion.yaml";
const turnWait = 60_000;
const savedRoute =
  /^\/api\/v2\/issues\/([^/?]+)\/(?:runs\/([^/?]+)\/reports|workflow\/waits\/[^/?]+)(?:\?|$)/;
const brokerKeys = "/var/run/legion/roles/.broker-keys";
const findSaved = "find . -path '*/saved/*.json' -type f";

const doors = ["dispatch", "envoy", "model", "daemon", "store", "nats"] as const;
type Door = (typeof doors)[number];
const streams: Door[] = ["daemon", "store"];
const actions = [
  "count",
  "delay",
  "lose-answer",
  "status",
  "hold",
  "late",
  "lose",
  "refuse",
] as const;
type Action = (typeof actions)[number];
type Order = {
  owner: string;
  issue: string;
  door: Door;
  action: Action;
  value: number;
  from?: string;
  match?: string;
  body?: string;
  answer?: string;
  times: number;
};
type Fault = Order & {
  until: number;
  requests: number;
  at: number[];
  most: number;
  keys: Map<string, number>;
  waiting: Set<() => void>;
};
type Seen = {
  door: Door;
  method: string;
  path: string;
  body: string;
  answer?: string;
  pod?: string;
};
type Published = {
  at: number;
  to: string;
  key: string;
  text: string;
  payload: unknown;
  status: number | null;
};
type Sent = {
  at: number;
  issue: string;
  kind: "report" | "wait";
  key: string;
  attempt: string | null;
  launch: number | null;
  run: string | null;
  from: string | null;
  own: boolean | null;
  status: number | null;
};
type Sender = { name: string; issue: string };
type Entrance = { door: Door; listen: number; upstream: URL };

function names(issue: string, text: string): boolean {
  return new RegExp(`(^|[^A-Z0-9])${issue}(?![0-9])`).test(text);
}

function decoded(path: string): string {
  try {
    return decodeURIComponent(path);
  } catch {
    return path;
  }
}

function meets(fault: Order, seen: Seen): boolean {
  if (fault.door !== seen.door || (fault.answer === undefined) !== (seen.answer === undefined))
    return false;
  const connects = seen.method === "CONNECT";
  if (seen.door === "nats" && (seen.pod || connects !== (fault.action === "refuse"))) return false;
  const own = seen.pod === fault.issue;
  const daemon = !own && ["dispatch", "envoy", "nats"].includes(seen.door);
  const text = `${decoded(seen.path)}\n${seen.body}\n${seen.answer ?? ""}`;
  const named = daemon && (connects ? fault.issue !== nobody : names(fault.issue, text));
  if (fault.from === "pod" ? !own : fault.from === "daemon" ? !named : !own && !named) return false;
  if (fault.from === "daemon" && fault.answer !== undefined && seen.pod) return false;
  if (fault.match && !new RegExp(fault.match).test(`${seen.method} ${decoded(seen.path)}`))
    return false;
  if (fault.answer !== undefined && !new RegExp(fault.answer).test(seen.answer ?? "")) return false;
  return !fault.body || new RegExp(fault.body).test(seen.body);
}

function note(fault: Fault, seen: Seen, key: string | undefined) {
  fault.requests++;
  fault.at.push(Date.now() / 1000);
  if (fault.body)
    fault.most = Math.max(fault.most, seen.body.match(new RegExp(fault.body, "g"))?.length ?? 0);
  if (key) fault.keys.set(key, (fault.keys.get(key) ?? 0) + 1);
}

function spent(fault: Fault): boolean {
  return fault.times > 0 && fault.requests >= fault.times;
}

function strongest(met: Fault[]): Fault | undefined {
  return met.toSorted((a, b) => actions.indexOf(b.action) - actions.indexOf(a.action))[0];
}

function recordOf(text: string): Record<string, unknown> | undefined {
  try {
    const said = JSON.parse(text);
    return typeof said === "object" && said !== null ? said : undefined;
  } catch {
    return undefined;
  }
}

function runOf(proof: string): string | null {
  const head = recordOf(Buffer.from(proof.split(".")[0], "base64url").toString("utf8"));
  const key = head?.jwk as { x?: string } | undefined;
  return key?.x?.slice(0, 12) ?? null;
}

function connecting(door: Door, pod: string | undefined): Seen {
  return { door, method: "CONNECT", path: "", body: "", pod };
}

function unpacked(answer: Buffer, encoding: string | undefined): string {
  return (encoding === "gzip" ? gunzipSync(answer) : answer).toString("utf8");
}

type Message = { subject: string; sid: string; reply: string; payload: string };
type Frame = { bytes: Buffer; message?: Message };
type Reader = { socket: net.Socket; address: string; toNats: Transform };

function framesIn(data: Buffer): { frames: Frame[]; left: Buffer } {
  const frames: Frame[] = [];
  let start = 0;
  for (let end = data.indexOf("\r\n"); end >= 0; end = data.indexOf("\r\n", start)) {
    const line = data.toString("utf8", start, end);
    const words = line.split(" ");
    const [verb] = words;
    let next = end + 2;
    if (verb === "INFO") {
      const { connect_urls: _others, ...info } = JSON.parse(line.slice(5));
      if (info.tls_required) throw new Error("the door nats cannot read TLS");
      frames.push({ bytes: Buffer.from(`INFO ${JSON.stringify(info)}\r\n`) });
    } else if (/^H?(MSG|PUB)$/.test(verb)) {
      const size = Number(words.pop());
      const headers = verb.startsWith("H") ? Number(words.pop()) : 0;
      if (!(headers >= 0 && size >= headers))
        throw new Error(`a message of NATS has no size: ${line}`);
      const payload = next + headers;
      next += size + 2;
      if (data.length < next) break;
      const [, subject = "", sid = "", reply = ""] = words;
      frames.push({
        bytes: data.subarray(start, next),
        message: { subject, sid, reply, payload: data.toString("utf8", payload, next - 2) },
      });
    } else if (["PING", "PONG", "+OK", "-ERR", "CONNECT", "SUB", "UNSUB"].includes(verb))
      frames.push({ bytes: data.subarray(start, next) });
    else throw new Error(`this is not NATS: ${JSON.stringify(line.slice(0, 40))}`);
    start = next;
  }
  return { frames, left: data.subarray(start) };
}

function storedAs(reply: string): string {
  if (!reply.startsWith("$JS.ACK.")) return "";
  const words = reply.split(".");
  const [stream, consumer, , number] = words.slice(words.length === 9 ? 2 : 4);
  return positionRead.test(consumer) ? "" : `${stream} ${consumer} ${number}`;
}

function emptyAnswer({ subject, sid }: Message): string {
  const status =
    "NATS/1.0 408 Request Timeout\r\nNats-Pending-Messages: 1\r\nNats-Pending-Bytes: 0\r\n\r\n";
  return `HMSG ${subject} ${sid} ${status.length} ${status.length}\r\n${status}\r\n`;
}

class PassThrough {
  readonly faults: Fault[] = [];
  readonly published: Published[] = [];
  readonly sent: Sent[] = [];
  readonly forgotten = new Set<unknown[]>();
  private pods = new Map<string, Sender>();
  private readonly lastPods = new Map<string, Sender>();
  private reading: Promise<void> | undefined;
  private readonly open = new Map<net.Socket, { door: Door; address: string }>();
  private readonly kept = new Map<string, { fault: Fault; socket: net.Socket }>();

  constructor(
    readonly entrances: Entrance[],
    private readonly podsByAddress: () => Promise<Map<string, Sender>>
  ) {}

  private readPods(): Promise<void> {
    this.reading ??= this.podsByAddress()
      .then((pods) => {
        this.pods = pods;
        for (const [address, pod] of pods) this.lastPods.set(address, pod);
      })
      .finally(() => {
        this.reading = undefined;
      });
    return this.reading;
  }

  private async podAt(door: Door, address: string | undefined): Promise<string | undefined> {
    const at = (address ?? "").replace(/^::ffff:/, "");
    const issue = this.pods.get(at)?.issue;
    if (issue === undefined || this.faults.some((fault) => fault.issue === issue))
      try {
        await this.readPods();
      } catch (error) {
        const stands = (fault: Fault) => fault.door === door && !spent(fault);
        if (this.faults.some((fault) => stands(fault) && fault.action !== "count")) throw error;
        console.error("the pods cannot be read, so the last reading decides:", error);
      }
    return this.pods.get(at)?.issue;
  }

  private meet(seen: Seen, key?: string): Fault | undefined {
    const met = this.faults.filter((fault) => !spent(fault) && meets(fault, seen));
    for (const fault of met) note(fault, seen, key);
    return strongest(met);
  }

  async on(order: Order) {
    if (!this.entrances.some(({ door }) => door === order.door))
      throw new Error(`no door ${order.door} stands here`);
    const fault: Fault = {
      ...order,
      until: Date.now() + longestFault,
      requests: 0,
      at: [],
      most: 0,
      keys: new Map(),
      waiting: new Set(),
    };
    this.faults.push(fault);
    try {
      await this.readPods();
    } catch (error) {
      this.end((one) => one === fault);
      throw error;
    }
    if (!this.faults.includes(fault)) throw new Error("the fault was ended while it started");
    if (fault.action !== "refuse") return;
    for (const [socket, { door, address }] of this.open) {
      const seen = connecting(door, this.pods.get(address)?.issue);
      if (socket.destroyed || spent(fault) || !meets(fault, seen)) continue;
      note(fault, seen, undefined);
      socket.destroy();
    }
  }

  private end(ends: (fault: Fault) => boolean) {
    for (const fault of this.faults.filter(ends)) {
      this.faults.splice(this.faults.indexOf(fault), 1);
      for (const go of fault.waiting) go();
    }
  }

  off(owner: string, only?: string) {
    this.end(
      ({ owner: of, door, action }) => of === owner && (!only || only === door || only === action)
    );
  }

  met(owner: string) {
    return this.faults
      .filter((fault) => fault.owner === owner)
      .map(({ door, action, requests, at, most, keys }) => ({
        door,
        action,
        requests,
        at,
        most,
        same: Math.max(0, ...keys.values()),
      }));
  }

  tick() {
    const now = Date.now();
    const late = this.faults.filter((fault) => now > fault.until);
    if (late.length > 0) {
      console.error("faults are ended, because nobody ended them in time:", late.length);
      this.end((fault) => late.includes(fault));
    }
    if (this.faults.length > 0)
      this.readPods().catch((error) => console.error("the pods cannot be read:", error));
  }

  private keep<T>(list: T[], one: T): T {
    list.push(one);
    if (list.length > mostKept) {
      list.shift();
      this.forgotten.add(list);
    }
    return one;
  }

  private send({ headers, socket, url }: http.IncomingMessage, body: string): Sent | undefined {
    const [, issue, attempt] = savedRoute.exec(url ?? "") ?? [];
    if (!issue) return;
    const said = recordOf(body);
    const about = (attempt ? said : said?.task_wait) as Record<string, unknown> | undefined;
    const one = this.keep<Sent>(this.sent, {
      at: Date.now() / 1000,
      issue: decoded(issue),
      kind: attempt ? "report" : "wait",
      key: String(headers["idempotency-key"] ?? ""),
      attempt: attempt ?? (typeof about?.attempt === "string" ? about.attempt : null),
      launch: typeof about?.launch === "number" ? about.launch : null,
      run: runOf(String(headers.dpop ?? "")),
      from: null,
      own: null,
      status: null,
    });
    const address = (socket.remoteAddress ?? "").replace(/^::ffff:/, "");
    this.readPods().then(
      () => {
        const pod = this.lastPods.get(address);
        one.from = pod?.name ?? null;
        one.own = pod?.issue === one.issue;
      },
      (error) => console.error("nobody knows who sent a report:", error)
    );
    return one;
  }

  private publish(body: string): Published | undefined {
    const said = recordOf(body);
    const to = said?.topic ?? said?.target_session;
    if (!said || typeof to !== "string") return;
    let payload = said.payload ?? null;
    if (typeof payload === "string")
      try {
        payload = JSON.parse(payload);
      } catch {}
    return this.keep<Published>(this.published, {
      at: Date.now() / 1000,
      to,
      key: String(said.dedupe_key || said.idempotency_key || ""),
      text: String(said.message ?? ""),
      payload,
      status: null,
    });
  }

  private handOn(
    { upstream }: Entrance,
    { method, url, headers }: http.IncomingMessage,
    body: Buffer,
    record: Published | Sent | undefined
  ) {
    const to = { host: upstream.hostname, port: upstream.port || 80, method, path: url, headers };
    const onward = http.request(to, (answer) => {
      if (record) record.status = answer.statusCode ?? null;
      answer.resume();
    });
    onward.on("error", (error) => console.error("a late message was not handed on:", error));
    onward.end(body);
  }

  listen() {
    return this.entrances.map((entrance) =>
      streams.includes(entrance.door) || entrance.door === "nats"
        ? this.streamDoor(entrance)
        : this.requestDoor(entrance)
    );
  }

  private hears(door: Door): boolean {
    return this.faults.some((fault) => fault.door === door && fault.answer !== undefined);
  }

  private frames(
    socket: net.Socket,
    take: (frame: Frame, onward: Transform) => Promise<void> | void
  ): Transform {
    let left = Buffer.alloc(0);
    const onward: Transform = new Transform({
      transform: async (chunk: Buffer, _encoding, done) => {
        try {
          const read = framesIn(Buffer.concat([left, chunk]));
          left = Buffer.from(read.left);
          for (const frame of read.frames) await take(frame, onward);
          done();
        } catch (error) {
          done(error as Error);
        }
      },
    });
    return onward.on("error", (error) => {
      console.error("a connection to NATS is cut, because its messages cannot be read:", error);
      socket.destroy();
    });
  }

  private async message(
    { bytes, message }: Frame,
    { socket, address, toNats }: Reader,
    onward: Transform
  ) {
    const name = storedAs(message?.reply ?? "");
    const kept = this.kept.get(name);
    if (!message || !name || (!kept && !this.faults.some(({ door }) => door === "nats")))
      return void onward.push(bytes);
    const { subject: path, payload: body, reply } = message;
    const pod = await this.podAt("nats", address);
    const seen: Seen = { door: "nats", method: "MSG", path, body, pod };
    const pass = () => {
      if (socket.destroyed) return;
      for (const fault of this.faults)
        if (fault.action === "count" && !spent(fault) && meets(fault, seen))
          note(fault, seen, undefined);
      onward.push(bytes);
    };
    if (pod) return pass();
    const fault =
      kept?.fault ??
      strongest(
        this.faults.filter((one) => one.action !== "count" && !spent(one) && meets(one, seen))
      );
    if (!fault) return pass();
    if (socket.destroyed) return;
    onward.push(emptyAnswer(message));
    if (fault.action === "lose") toNats.push(`PUB ${reply} 4\r\n+ACK\r\n`);
    if (kept && !kept.socket.destroyed) return;
    if (!kept) note(fault, seen, undefined);
    this.kept.set(name, { fault, socket });
    if (fault.action === "hold")
      fault.waiting.add(() => {
        this.kept.delete(name);
        pass();
      });
  }

  private streamDoor({ door, listen, upstream }: Entrance): net.Server {
    const server = net.createServer({ allowHalfOpen: true }, async (socket) => {
      socket.on("error", () => socket.destroy());
      const address = (socket.remoteAddress ?? "").replace(/^::ffff:/, "");
      this.open.set(socket, { door, address });
      socket.on("close", () => this.open.delete(socket));
      let pod: string | undefined;
      if (this.faults.some((fault) => fault.door === door)) {
        try {
          pod = await this.podAt(door, address);
          if (socket.destroyed) return;
          const fault = this.meet(connecting(door, pod));
          if (fault?.action === "refuse") return void socket.destroy();
        } catch (error) {
          console.error("a connection is refused, because its pod cannot be read:", error);
          return void socket.destroy();
        }
      }
      if (socket.destroyed) return;
      const onward = net.connect({
        host: upstream.hostname,
        port: Number(upstream.port),
        allowHalfOpen: true,
      });
      onward.on("error", () => socket.destroy());
      onward.on("close", () => socket.destroy());
      socket.on("close", () => onward.destroy());
      onward.once("data", (answer) => {
        if (this.hears(door))
          this.meet({ ...connecting(door, pod), answer: answer.toString("latin1") });
      });
      if (door !== "nats") {
        socket.pipe(onward).pipe(socket);
        return;
      }
      const toNats = this.frames(socket, ({ bytes }, to) => void to.push(bytes));
      const reader = { socket, address, toNats };
      socket.pipe(toNats).pipe(onward);
      onward.pipe(this.frames(socket, (frame, to) => this.message(frame, reader, to))).pipe(socket);
    });
    return server.listen(listen);
  }

  private requestDoor(entrance: Entrance): http.Server {
    const { door, listen, upstream } = entrance;
    const server = http.createServer(async (request, response) => {
      const chunks: Buffer[] = [];
      let fault: Fault | undefined;
      let record: Published | Sent | undefined;
      let seen: Seen | undefined;
      const saved =
        door === "dispatch" && request.method === "PUT" && savedRoute.test(request.url ?? "");
      if (door === "envoy" || saved || this.faults.some((one) => one.door === door)) {
        try {
          let size = 0;
          for await (const chunk of request.iterator({ destroyOnReturn: false })) {
            chunks.push(chunk);
            size += chunk.length;
            if (size > largestBody) break;
          }
          const body = Buffer.concat(chunks).toString("utf8");
          if (door === "envoy") record = this.publish(body);
          if (saved) record = this.send(request, body);
          if (this.faults.some((one) => one.door === door)) {
            seen = {
              door,
              method: request.method ?? "",
              path: request.url ?? "/",
              body,
              pod: await this.podAt(door, request.socket.remoteAddress),
            };
            fault = this.meet(seen, String(request.headers["idempotency-key"] ?? ""));
          }
        } catch (error) {
          console.error("a request is refused, because it or its pod cannot be read:", error);
          return void request.socket.destroy();
        }
      }
      let gone = false;
      response.on("close", () => {
        gone = true;
      });
      switch (fault?.action) {
        case "refuse":
          return void request.socket.destroy();
        case "status":
          response.writeHead(fault.value, { "content-type": "application/json" });
          return void response.end(
            JSON.stringify({
              type: "error",
              error: { type: "agent_staging", message: `a fault answers ${fault.value}` },
            })
          );
        case "late": {
          const body = Buffer.concat(chunks);
          fault.waiting.add(() => this.handOn(entrance, request, body, record));
          response.writeHead(200, { "content-type": "application/json" });
          return void response.end("{}");
        }
        case "delay":
          await Bun.sleep(fault.value * 1000);
          break;
        case "hold": {
          const { promise, resolve } = Promise.withResolvers<void>();
          fault.waiting.add(resolve);
          response.on("close", resolve);
          await promise;
          fault.waiting.delete(resolve);
          break;
        }
      }
      if (gone) return;
      const onward = http.request(
        {
          host: upstream.hostname,
          port: upstream.port || 80,
          method: request.method,
          path: request.url,
          headers: request.headers,
        },
        (answer) => {
          if (record) record.status = answer.statusCode ?? null;
          if (fault?.action === "lose-answer") {
            answer.resume();
            return void answer.on("end", () => request.socket.destroy());
          }
          response.writeHead(answer.statusCode ?? 502, answer.rawHeaders);
          if (seen && this.hears(door)) {
            const parts: Buffer[] = [];
            answer.on("data", (part) => parts.push(part));
            answer.on("end", () => {
              try {
                const text = unpacked(Buffer.concat(parts), answer.headers["content-encoding"]);
                this.meet({ ...seen, answer: text });
              } catch (error) {
                console.error("an answer cannot be read:", error);
              }
            });
          }
          answer.pipe(response);
          answer.on("error", () => request.socket.destroy());
        }
      );
      onward.on("error", () => request.socket.destroy());
      response.on("close", () => onward.destroy());
      for (const chunk of chunks) onward.write(chunk);
      if (request.readableEnded) onward.end();
      else request.pipe(onward);
    });
    server.on("upgrade", (_request, socket) => {
      console.error(`an upgrade of a connection is not handed on at the door ${door}`);
      socket.destroy();
    });
    server.requestTimeout = 0;
    return server.listen(listen);
  }
}

function entrancesOf(setting: string): Entrance[] {
  return setting
    .split(/\s+/)
    .filter((each) => each !== "")
    .map((each) => {
      const [, door, listen, upstream] = /^([a-z]+)=(\d+)=(http:\/\/[^/=]+)$/.exec(each) ?? [];
      if (!upstream || !doors.includes(door as Door))
        throw new Error(`AGENT_STAGING_DOORS has ${each}, want DOOR=PORT=http://HOST:PORT`);
      return { door: door as Door, listen: Number(listen), upstream: new URL(upstream) };
    });
}

type Asked = { verb: string; issue: string; order?: Order; only?: string; before: string };
async function turn(through: PassThrough, asked: Asked): Promise<unknown> {
  const { verb, issue, order, only, before } = asked;
  const stands = through.entrances.find(({ door }) => door === "dispatch")?.upstream.hostname;
  if (stands !== before)
    throw new Error(`the pass-through stands before ${stands}, not before ${before}`);
  if (verb === "on" && order) await through.on(order);
  if (verb === "off") through.off(issue, only);
  if (verb === "met") return through.met(issue);
  if (verb === "doors") return through.entrances.map(({ door, listen }) => ({ door, listen }));
  if (verb !== "published" && verb !== "sent") return null;
  if (through.forgotten.has(through[verb])) throw new Error("older messages are forgotten");
  const at = verb === "sent" ? "dispatch" : "envoy";
  if (!through.entrances.some((one) => one.door === at))
    throw new Error(`no door ${at} stands here`);
  if (verb === "sent") return through.sent.filter((one) => one.issue === issue);
  return through.published.filter((one) => names(issue, JSON.stringify(one)));
}

async function serve() {
  const entrances = entrancesOf(required("AGENT_STAGING_DOORS"));
  const through = new PassThrough(entrances, async () => {
    const found = (await podsWith("")).filter((pod) => pod.ip !== "");
    found.sort((a, b) => Number(a.live) - Number(b.live));
    return new Map(found.map((pod) => [pod.ip, senderOf(pod)]));
  });
  setInterval(() => through.tick(), 1000);
  through.listen();
  Bun.serve({
    hostname: "127.0.0.1",
    port: switchPort,
    async fetch(request) {
      try {
        return Response.json({ answer: await turn(through, (await request.json()) as Asked) });
      } catch (error) {
        return Response.json({ error: String(error) });
      }
    },
  });
  for (const { door, listen, upstream } of entrances)
    console.log(`${door}: ${listen} hands on to ${upstream.origin}`);
}

function required(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`set ${name}`);
  return value;
}

class NothingEnded extends Error {}

async function run(
  argv: string[],
  env?: Record<string, string | undefined>,
  input?: string
): Promise<string> {
  const stdin = input === undefined ? "ignore" : Buffer.from(input);
  const child = Bun.spawn(argv, { stdin, stdout: "pipe", stderr: "pipe", env });
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0)
    throw new Error(`${argv.slice(0, 6).join(" ")}: exit ${code}: ${err.trim().slice(0, 600)}`);
  return out;
}

async function kubectlWith(input: string | undefined, ...args: string[]): Promise<string> {
  const context = process.env.AGENT_STAGING_CONTEXT;
  if (targetMode() === "scratch" && !context?.startsWith("kind-"))
    throw new Error(
      `AGENT_STAGING_CONTEXT is ${context ?? "not set"}, want the kind cluster of this copy`
    );
  const cluster = context ? ["--context", context] : ["--kubeconfig", "/dev/null"];
  const namespace = ["--namespace", required("AGENT_STAGING_NAMESPACE")];
  return run(["kubectl", ...cluster, ...namespace, ...args], undefined, input);
}
function kubectl(...args: string[]): Promise<string> {
  return kubectlWith(undefined, ...args);
}

type PodItem = {
  metadata: {
    name: string;
    uid: string;
    labels?: Record<string, string>;
    deletionTimestamp?: string;
    deletionGracePeriodSeconds?: number;
  };
  spec?: {
    nodeName?: string;
    containers?: {
      name: string;
      readinessProbe?: { periodSeconds?: number; failureThreshold?: number };
    }[];
  };
  status?: {
    podIP?: string;
    phase?: string;
    containerStatuses?: { name: string; ready: boolean; restartCount: number }[];
    conditions?: { type: string; status: string; lastTransitionTime?: string }[];
  };
};
type Pod = {
  name: string;
  uid: string;
  node: string;
  phase: string;
  ready: boolean;
  restarts: number;
  starts: number;
  ip: string;
  issue: string;
  role: string;
  live: boolean;
};
function podFrom(item: PodItem): Pod {
  const launcher = item.status?.containerStatuses?.find(({ name }) => name === "roles");
  return {
    name: item.metadata.name,
    uid: item.metadata.uid,
    node: item.spec?.nodeName ?? "",
    phase: item.status?.phase ?? "",
    ready: launcher?.ready ?? false,
    restarts: launcher?.restartCount ?? 0,
    starts: (item.status?.containerStatuses ?? []).reduce((sum, one) => sum + one.restartCount, 0),
    ip: item.status?.podIP ?? "",
    issue: item.metadata.labels?.["legion.dev/issue"] ?? "",
    role: item.metadata.labels?.["legion.dev/role"] ?? "",
    live:
      item.metadata.deletionTimestamp === undefined &&
      !["Succeeded", "Failed"].includes(item.status?.phase ?? ""),
  };
}
function senderOf({ name, issue, role }: Pod): Sender {
  return { name, issue: issue || role };
}
async function itemsWith(selector: string): Promise<PodItem[]> {
  return JSON.parse(await kubectl("get", "pods", "--selector", selector, "--output", "json")).items;
}
async function podsWith(selector: string): Promise<Pod[]> {
  return (await itemsWith(selector)).map(podFrom);
}

function lookAt(item: PodItem) {
  const { name, uid, node, phase, ready, restarts } = podFrom(item);
  const probe = item.spec?.containers?.find((each) => each.name === "roles")?.readinessProbe;
  const answers = item.status?.conditions?.find(({ type }) => type === "ContainersReady");
  const { deletionTimestamp: gone = "", deletionGracePeriodSeconds: grace = 0 } = item.metadata;
  return {
    ...{ name, uid, node, phase, ready, restarts },
    probe: probe ? { period: probe.periodSeconds, failures: probe.failureThreshold } : null,
    unready:
      !ready && answers?.status === "False"
        ? Date.parse(answers.lastTransitionTime ?? "") / 1000
        : null,
    ending: gone === "" ? null : Date.parse(gone) / 1000 - grace,
  };
}

async function podOf(issue: string): Promise<Pod | undefined> {
  const live = (await podsWith(`legion.dev/issue=${issue}`)).filter((pod) => pod.live);
  if (live.length > 1) throw new Error(`${issue} has ${live.length} live pods`);
  return live[0];
}

async function needPod(issue: string): Promise<Pod> {
  const pod = await podOf(issue);
  if (!pod) throw new Error(`${issue} has no live pod`);
  return pod;
}

function inPod(pod: Pod, ...argv: string[]): Promise<string> {
  const container = pod.issue === "" ? "controller" : "roles";
  return kubectl("exec", pod.name, "--container", container, "--", ...argv);
}

async function ask(question: Omit<Asked, "before">): Promise<unknown> {
  const asked: Asked = { ...question, before: required("AGENT_STAGING_DISPATCH_HOST") };
  const [pod, ...others] = (await podsWith(passThrough)).filter((found) => found.live);
  if (!pod || others.length > 0)
    throw new Error("the pass-through does not run here, so no fault can start");
  const init = JSON.stringify({ method: "POST", body: JSON.stringify(asked) });
  const call = `console.log(await (await fetch("http://127.0.0.1:${switchPort}", ${init})).text())`;
  const said = JSON.parse(await kubectl("exec", pod.name, "--", "bun", "-e", call));
  if (said.error) throw new Error(said.error);
  return said.answer;
}

async function filesOf(pod: Pod, find: string): Promise<[string, string][]> {
  const script = `cd ${stateDir} && names=$(${find}) || exit 1
    [ -z "$names" ] || printf '%s\\n' "$names" | while IFS= read -r f; do
      if c=$(base64 -w0 "$f"); then printf '%s\\t%s\\n' "$f" "$c"; elif [ -e "$f" ]; then exit 1; fi; done || exit 1
    echo end`;
  const lines = (await inPod(pod, "sh", "-c", script)).trimEnd().split("\n");
  if (lines.pop() !== "end") throw new Error("the pod's disk was not read to its end");
  return lines.map((line) => {
    const [path, content] = line.split("\t");
    return [path, Buffer.from(content, "base64").toString("utf8")];
  });
}

type Workflow = {
  attempts: {
    definition: { role: string };
    launches: { agent_key?: string; session?: string; ended_at?: string | null }[];
  }[];
};
function targetMode(): "staging" | "scratch" {
  const mode = process.env.STAGING_RUN_TARGET ?? "staging";
  if (mode !== "staging" && mode !== "scratch")
    throw new Error(`STAGING_RUN_TARGET is ${mode}, want staging or scratch`);
  return mode;
}

function manifest(): { issue?: string; target?: { mode?: string; dispatch?: string } } {
  return JSON.parse(readFileSync(required("STAGING_RUN_MANIFEST"), "utf8"));
}

function dispatchURL(): string {
  const url = required("STAGING_RUN_DISPATCH_URL");
  if (targetMode() === "scratch" && new URL(url).origin !== manifest().target?.dispatch)
    throw new Error("STAGING_RUN_DISPATCH_URL is not the Dispatch of this copy");
  return url;
}

async function dispatch(...args: string[]): Promise<string> {
  const { DISPATCH_URL: _url, DISPATCH_TOKEN: _token, ...own } = process.env;
  const env =
    targetMode() === "scratch"
      ? {
          ...Object.fromEntries(
            Object.entries(own).filter(([name]) => !/^(DISPATCH|AGENT_SECRETS)_/.test(name))
          ),
          DISPATCH_TOKEN: required("STAGING_RUN_SCRATCH_TOKEN"),
          DISPATCH_SESSION_ID: "staging-run-probe",
          DISPATCH_HOST: "omp",
          ENVOY_CONFIG_FILE: "/nonexistent/envoy.json",
        }
      : { ...own, AGENT_SECRETS_URL: required("STAGING_RUN_BROKER_URL") };
  return run([required("STAGING_RUN_DISPATCH_BIN"), ...args], {
    ...env,
    DISPATCH_URL: dispatchURL(),
  });
}
async function workOf(issue: string): Promise<Workflow> {
  return JSON.parse(await dispatch("api", "--path", `/api/v2/issues/${issue}/workflow`));
}

function agentsIn(work: Workflow, role: string): string[] {
  const keys = work.attempts
    .filter((attempt) => attempt.definition.role === role)
    .flatMap((attempt) => attempt.launches.map((launch) => launch.agent_key ?? ""));
  const found = [...new Set([role, ...keys])].filter((key) => key !== "");
  if (found.some((key) => !/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(key)))
    throw new Error("an agent has a key that is no name");
  return found;
}

function sessionOf(work: Workflow, agent: string): string | null {
  const named = work.attempts
    .flatMap((attempt) => attempt.launches)
    .filter((launch) => launch.agent_key === agent && launch.session);
  return (named.findLast((launch) => !launch.ended_at) ?? named.at(-1))?.session ?? null;
}

function sessionsOf(work: Workflow, agents: string[]): { all: string[]; runs: boolean } {
  const launches = work.attempts
    .flatMap((attempt) => attempt.launches)
    .filter((launch) => agents.includes(launch.agent_key ?? "") && launch.session);
  return {
    all: [...new Set(launches.flatMap((launch) => launch.session || []))],
    runs: launches.some((launch) => !launch.ended_at),
  };
}

function factsOf(report: unknown): (string | number)[] {
  const said = (report ?? {}) as Record<string, string | undefined> & {
    pull_request?: { number?: number };
  };
  return [said.summary, said.body, said.commit, said.pull_request?.number].map((fact) =>
    typeof fact === "string" ? fact.replace(/\r\n?/g, "\n") : (fact ?? "")
  );
}

function savedIn(files: [string, string][]) {
  const answers = new Map(
    files
      .filter(([path]) => path.endsWith(".answer.json"))
      .map(([path, text]) => [path.replace(/\.answer\.json$/, ""), JSON.parse(text).body])
  );
  const all = files
    .filter(([path]) => !path.endsWith(".answer.json"))
    .map(([path, text]) => [path.replace(/\.json$/, ""), JSON.parse(text)] as const)
    .sort(([, one], [, other]) => Date.parse(one.saved_at) - Date.parse(other.saved_at))
    .map(([path, { kind, key, attempt, launch, saved_at, body }]) => {
      const said = typeof body === "string" ? JSON.parse(body) : body;
      const answer = answers.get(path) ?? null;
      return { kind, one: { key, attempt, launch, saved_at, answer }, said };
    });
  const of = (kind: string) => all.filter((each) => each.kind === kind);
  return {
    reports: of("report").map(({ one: { answer, ...one }, said }) => ({
      ...one,
      facts: factsOf(said),
      answer,
    })),
    waits: of("wait").map(({ one, said }) => ({ ...one, wait: said ?? null })),
  };
}

function unansweredIn(files: [string, string][]): string[] {
  const paths = new Set(files.map(([path]) => path));
  return files
    .filter(([path, text]) => !path.endsWith(".answer.json") && JSON.parse(text).kind === "report")
    .map(([path]) => path)
    .filter((path) => !paths.has(path.replace(/\.json$/, ".answer.json")));
}
async function loseSaved(issue: string): Promise<string[]> {
  const pod = await needPod(issue);
  const lost = unansweredIn(await filesOf(pod, findSaved));
  if (lost.length === 0) throw new Error("no saved report waits for an answer");
  await inPod(pod, "sh", "-c", `cd ${stateDir} && rm -- "$@"`, "sh", ...lost);
  return lost;
}

async function sendCopy(url: string, key: string, launch: number, pem: string) {
  const { createPublicKey } = require("node:crypto") as typeof import("node:crypto");
  const { readFileSync } = require("node:fs") as typeof import("node:fs");
  const headers: Record<string, string> = { "idempotency-key": key };
  if (pem !== "") {
    const jwk = createPublicKey(readFileSync(pem)).export({ format: "jwk" });
    headers.dpop = `${Buffer.from(JSON.stringify({ alg: "ES256", jwk })).toString("base64url")}..`;
  }
  const body = JSON.stringify({ launch });
  const answer = await fetch(url, { method: "PUT", headers, body }).catch(() => null);
  console.log(JSON.stringify(answer?.status ?? null));
}
const copyBy = (...words: Parameters<typeof sendCopy>) =>
  `await (${sendCopy})(${words.map((each) => JSON.stringify(each)).join(", ")})`;
async function copySaved(issue: string, who: string, role: string) {
  const pod = await needPod(issue);
  const [report] = savedIn(await filesOf(pod, findSaved)).reports;
  if (!report) throw new Error("no report is saved");
  const doors = (await ask({ verb: "doors", issue })) as Pick<Entrance, "door" | "listen">[];
  const [through] = (await podsWith(passThrough)).filter((found) => found.live);
  const { listen } = doors.find(({ door }) => door === "dispatch") ?? {};
  if (!listen || !through?.ip) throw new Error("no door dispatch stands here");
  const url = `http://${through.ip}:${listen}/api/v2/issues/${issue}/runs/${report.attempt}/reports`;
  const copy = (pem: string) => copyBy(url, report.key, report.launch, pem);
  if (who === "daemon") return kubectl("exec", daemonName(), "--", "bun", "-e", copy(""));
  if (who !== "agent") throw new Error(`nobody is called ${who}`);
  const work = await workOf(issue);
  const keys = agentsIn(work, role);
  const processes = processesIn(await inPod(pod, "bun", "-e", listing));
  const running = (await runningIn(issue, work, processes)).find((each) =>
    keys.includes(each.agent)
  );
  if (!running) throw new Error(`no agent of the ${role} runs`);
  return inPod(pod, "bun", "-e", copy(`${brokerKeys}/${running.slot}/key.pem`));
}

type Process = {
  pid: number;
  parent: number;
  name: string;
  word: string;
  role: string;
  generation: number | null;
  agent: string;
  claude: boolean;
  codex: boolean;
  hidden: boolean;
};
function listProcesses() {
  const { readdirSync, readFileSync } = require("node:fs") as typeof import("node:fs");
  const wanted = /^(LEGION_ROLE|LEGION_GENERATION|XDG_STATE_HOME|CLAUDE_CONFIG_DIR|CODEX_HOME)=/;
  const found = [];
  let seen = false;
  for (const pid of readdirSync("/proc").filter((name) => /^\d+$/.test(name)))
    try {
      const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
      const [state, parent] = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
      if (state === "Z" || state === "X") continue;
      let settings: string[] = [];
      let hidden = false;
      try {
        settings = readFileSync(`/proc/${pid}/environ`, "utf8").split("\0");
        seen ||= settings.length > 1;
      } catch (error) {
        hidden = ["EACCES", "EPERM"].includes((error as NodeJS.ErrnoException).code ?? "");
      }
      found.push({
        pid: Number(pid),
        parent: Number(parent),
        name: readFileSync(`/proc/${pid}/comm`, "utf8").trim(),
        word: readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0")[1] ?? "",
        settings: settings.filter((each) => wanted.test(each)),
        hidden,
      });
    } catch {}
  console.log(JSON.stringify(seen ? found : null));
}
const listing = `(${listProcesses})()`;

type Listed = {
  pid: number;
  parent: number;
  name: string;
  word: string;
  settings: string[];
  hidden: boolean;
};
function processesIn(text: string): Process[] {
  const listed = JSON.parse(text) as Listed[] | null;
  if (!listed) throw new Error("no process of the pod can be read");
  return listed.map(({ settings, ...process }) => {
    const env = new Map(
      settings.map((each) => [each.replace(/=.*/s, ""), each.replace(/^[^=]*=/, "")])
    );
    const home =
      env.get("CLAUDE_CONFIG_DIR") ?? env.get("CODEX_HOME") ?? env.get("XDG_STATE_HOME") ?? "";
    const generation = Number(env.get("LEGION_GENERATION") ?? "");
    return {
      ...process,
      role: env.get("LEGION_ROLE") ?? "",
      generation: generation > 0 ? generation : null,
      agent: home.startsWith(`${stateDir}/`) ? home.slice(stateDir.length + 1).split("/")[0] : "",
      claude: env.has("CLAUDE_CONFIG_DIR"),
      codex: env.has("CODEX_HOME"),
    };
  });
}

function programsIn(processes: Process[]) {
  const agents = new Map<string, Process[]>();
  for (const each of processes)
    if (each.agent !== "") agents.set(each.agent, [...(agents.get(each.agent) ?? []), each]);
  return [...agents].map(([agent, own]) => {
    const below = (parent: number): Process[] => own.filter((each) => each.parent === parent);
    const tops = own.filter(
      (each) => each.name !== "envoy-agent" && !own.some(({ pid }) => pid === each.parent)
    );
    const claude = own.some((each) => each.claude);
    const codex = !claude && own.some((each) => each.codex);
    const leadsToOmp = (each: Process): boolean =>
      each.name === "omp" || below(each.pid).some(leadsToOmp);
    const omp: Process[] = [];
    for (let next = claude || codex ? [] : tops.filter(leadsToOmp); next.length > 0; ) {
      const direct = omp.length > 0 ? next.filter(({ name }) => name === "omp") : [];
      const [oldest] = (direct.length > 0 ? direct : next).sort((a, b) => a.pid - b.pid);
      omp.push(oldest);
      next = oldest.name === "omp" ? [] : below(oldest.pid).filter(leadsToOmp);
    }
    const program = omp.length > 0 ? omp : [...tops];
    if (claude && !tops.some(({ name }) => name === "claude"))
      for (const each of program)
        if (each.name !== "claude")
          program.push(...below(each.pid).filter(({ name }) => name === "claude"));
    const known = own.find((each) => each.role !== "") ?? own[0];
    return {
      role: known.role,
      agent,
      program: claude
        ? "claude-code"
        : codex
          ? "codex"
          : omp.length > 0
            ? "omp"
            : [...new Set(tops.map(({ name }) => name))].sort().join(", "),
      pids: program.map(({ pid }) => pid),
      generation: known.generation,
      processes: own.length,
    };
  });
}

const adapter = "/claude-agent-acp/dist/index.js";
const codexAdapter = "/codex-acp/dist/index.js";
type Program = {
  agent: string;
  role: string;
  generation: number | null;
  way: "v1" | "v2";
  claude: boolean;
  codex: boolean;
  pids: number[];
};
function startedIn(processes: Process[]): Program[] {
  const below = (top: Process): Process[] =>
    processes
      .filter(({ parent }) => parent === top.pid)
      .flatMap((each) => (["claude", "omp", "codex"].includes(each.name) ? [each] : below(each)));
  return processes.flatMap((top) => {
    const codex = top.word.endsWith(codexAdapter);
    const relayed = codex || top.word.endsWith(adapter);
    if (top.agent === "" || (!relayed && top.word !== "worker-shim")) return [];
    const found = below(top);
    if (!relayed && found.length === 0) return [];
    const { agent, role, generation } = top;
    return {
      agent,
      role,
      generation,
      way: relayed ? "v2" : "v1",
      claude: (relayed && !codex) || found.some(({ name }) => name === "claude"),
      codex,
      pids: [...(relayed ? [top.pid] : []), ...found.map(({ pid }) => pid)],
    };
  });
}

async function programsOf(pod: Pod): Promise<Program[]> {
  const processes = processesIn(await inPod(pod, "bun", "-e", listing));
  const hidden = processes.find((each) => each.hidden);
  if (hidden) throw new Error(`nobody can read whose process ${hidden.pid} (${hidden.name}) is`);
  return startedIn(processes);
}

type Claim = {
  token: string;
  role: string;
  generation: number;
  state: string;
  inTurn: boolean;
  session: string;
  sessionFile?: string;
  lastDeathCause?: string;
  lastStartFailure?: string;
  locator?: { sandbox?: { podUid: string } };
};
const findConfig = `f=''; for c in /proc/[0-9]*/cmdline; do a=$(tr '\\0' '\\n' 2>/dev/null <"$c") || continue
    case $a in *legion*start*) f=$(printf '%s\\n' "$a" | sed -n -e 's/^--config=//p' -e '/^--config$/{n;p;}')
      [ -z "$f" ] || break;; esac; done; [ -n "$f" ] || exit 1`;
const asOperator = `t=$(sed -n 's/^operator_token_file: *//p' "$f"); [ -n "$t" ] || exit 1
    exec legion "$@" --config "$f" --operator-token-file "$t"`;
function operator(...words: string[]): Promise<string> {
  const script = `${findConfig}; ${asOperator}`;
  return kubectl("exec", daemonName(), "--", "sh", "-c", script, "sh", ...words);
}
async function claimsOf(...only: string[]): Promise<Claim[]> {
  return JSON.parse(await operator("claims", "list", "--json", ...only)).claims;
}

function claimSaid(claim: Claim) {
  const { token, role, state, generation } = claim;
  return {
    ...{ agent: token, role, state, generation },
    pod: claim.locator?.sandbox?.podUid ?? null,
    died: claim.lastDeathCause ?? null,
    failed: claim.lastStartFailure ?? null,
  };
}

function slotOf(claim: Claim, issue: string): string | undefined {
  if (claim.role === "controller") return claim.role;
  return claim.token.split(`-${issue.toLowerCase()}-`)[1];
}

// An agent that starts while the pod of its issue runs takes a free place of that pod, and its directory has the name of
// the place. Only the session says which agent of the plan that is, and a place can get another agent later.
const place = /^place-[1-9]\d*$/;
function namedBy(
  slots: string[],
  work: Workflow,
  claims: Claim[],
  issue: string
): Map<string, string> {
  const launches = work.attempts.flatMap((attempt) => attempt.launches);
  const keys = [...new Set(launches.flatMap(({ agent_key }) => agent_key || []))];
  const nameOf = (slot: string) => {
    const session = claims.find((each) => slotOf(each, issue) === slot)?.session;
    return keys.find((key) => session && sessionOf(work, key) === session) ?? slot;
  };
  return new Map(slots.map((slot) => [slot, place.test(slot) ? nameOf(slot) : slot]));
}
async function runningIn(issue: string, work: Workflow, processes: Process[]) {
  const running = programsIn(processes);
  const slots = running.map(({ agent }) => agent);
  const claims = slots.some((slot) => place.test(slot)) ? await claimsOf("--issue", issue) : [];
  const names = namedBy(slots, work, claims, issue);
  return running.map((each) => ({
    ...each,
    slot: each.agent,
    agent: names.get(each.agent) ?? each.agent,
  }));
}

function talksOf(agents: string[], sessions: string[]): string {
  if (sessions.some((session) => !/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(session)))
    throw new Error("a session has an ID that is no name");
  const paths = [
    ...agents.map((key) => `-path './${key}/claude/projects/*.jsonl'`),
    ...sessions.map((session) => `-path './place-*/claude/projects/*/${session}.jsonl'`),
    ...agents.map((key) => `-path './${key}/codex/sessions/*/rollout-*.jsonl'`),
    ...sessions.map((session) => `-path './place-*/codex/sessions/*/rollout-*-${session}.jsonl'`),
  ];
  return `find . \\( ${paths.join(" -o ")} \\) -type f`;
}

async function agentsOf(issue: string): Promise<{ claims: Claim[]; pods: Pod[] }> {
  const [own, all, pod, controllers] = await Promise.all([
    claimsOf("--issue", issue),
    claimsOf(),
    podOf(issue),
    podsWith("legion.dev/role=controller"),
  ]);
  const claims = [...own, ...all.filter(({ role }) => role === "controller")];
  const holds = ({ uid }: Pod) => claims.some((each) => each.locator?.sandbox?.podUid === uid);
  return {
    claims,
    pods: [...(pod ? [pod] : []), ...controllers.filter((each) => each.live && holds(each))],
  };
}

function claimedBy(claims: Claim[], issue: string, role: string): string[] {
  return claims
    .filter((claim) => claim.role === role || slotOf(claim, issue) === role)
    .flatMap(({ session }) => session || []);
}

function startsIn(pod: string, issue: string, claims: Claim[], programs: Program[]) {
  const starts = programs.map((program) => {
    const claim = claims.find((each) => slotOf(each, issue) === program.agent);
    if (!claim || claim.generation !== program.generation)
      throw new Error(`the daemon does not have start ${program.generation} of ${program.agent}`);
    const { token, role, generation, inTurn } = claim;
    const start = { agent: token, role, generation, way: program.way, turn: inTurn };
    return { start, claim, program };
  });
  for (const { token, state, locator } of claims)
    if (
      state === "running" &&
      locator?.sandbox?.podUid === pod &&
      !starts.some(({ claim }) => claim.token === token)
    )
      throw new Error(`the daemon says that ${token} runs, and its pod has no program of it`);
  return starts;
}

function sessionsDatabase(): string {
  const { readdirSync, readFileSync } = require("node:fs") as typeof import("node:fs");
  for (const pid of readdirSync("/proc").filter((name) => /^\d+$/.test(name)))
    try {
      const settings = readFileSync(`/proc/${pid}/environ`, "utf8").split("\0");
      const named = settings.find((each) => each.startsWith("OMP_SESSION_SQL_DSN_FILE="));
      if (named) return readFileSync(named.slice(named.indexOf("=") + 1), "utf8").trim();
    } catch {}
  throw new Error("no process names the database of the conversations");
}

type Wanted = { glob: string; file: string };
async function readTalks(wanted: Wanted[]) {
  const { readFileSync } = require("node:fs") as typeof import("node:fs");
  const talk = (text: string) => {
    const ids = new Set<string>();
    for (const line of text.split("\n"))
      try {
        const one = JSON.parse(line);
        const id =
          one.uuid ??
          (one.type === "session" ? undefined : one.id) ??
          (one.type === "response_item"
            ? (one.payload?.id ?? `${one.timestamp}#${ids.size}`)
            : undefined);
        if (typeof id === "string") ids.add(id);
      } catch {}
    const [first] = ids;
    return first === undefined ? null : { first, entries: ids.size };
  };
  const stored = async (file: string) => {
    const sql = new Bun.SQL(sessionsDatabase(), { max: 1 });
    try {
      const [row] = await sql`select f.content || coalesce((
          select string_agg(p.content, '' order by p.start_offset)
          from public.omp_session_files_parts p where p.path = f.path), '') as text
        from public.omp_session_files f where f.path = ${file}`;
      return row ? talk(row.text) : null;
    } catch (error) {
      const { code } = error as { code?: unknown };
      throw new Error(`the database of the conversations gives no answer: ${code}`);
    } finally {
      await sql.close();
    }
  };
  const found = [];
  for (const { glob, file } of wanted) {
    const [path] = glob === "" ? [] : new Bun.Glob(glob).scanSync({ cwd: "/", absolute: true });
    if (path) found.push(talk(readFileSync(path, "utf8")));
    else found.push(file === "" ? null : await stored(file));
  }
  console.log(JSON.stringify(found));
}

async function startsOf(issue: string) {
  const { claims, pods } = await agentsOf(issue);
  const startsAt = async (pod: Pod) => {
    const starts = startsIn(pod.uid, issue, claims, await programsOf(pod));
    const wanted = starts.map(({ claim: { session, sessionFile = "" }, program }): Wanted => {
      if (session === "") return { glob: "", file: "" };
      if (program.codex) {
        const home = `${stateDir.slice(1)}/${program.agent}/codex/sessions`;
        return { glob: `${home}/*/*/*/rollout-*-${session}.jsonl`, file: "" };
      }
      if (!program.claude) return { glob: "", file: sessionFile };
      const home = `${stateDir.slice(1)}/${program.agent}/claude/projects`;
      return { glob: `${home}/*/${session}.jsonl`, file: "" };
    });
    const read = `${sessionsDatabase}\nawait (${readTalks})(${JSON.stringify(wanted)})`;
    const talks: ({ first: string; entries: number } | null)[] = JSON.parse(
      await inPod(pod, "bun", "-e", read)
    );
    return starts.map(({ start, claim }, at) => ({
      ...start,
      conversation: talks[at] && { id: claim.session, ...talks[at] },
    }));
  };
  return (await Promise.all(pods.map(startsAt))).flat();
}

function freeze(pids: string, seconds = 30): string {
  return `{ sleep ${seconds}; kill -CONT ${pids}; } >/dev/null 2>&1 & kill -STOP ${pids}`;
}

function pauseTree(top: number) {
  const { readdirSync, readFileSync } = require("node:fs") as typeof import("node:fs");
  const stopped = new Set<number>();
  const running = () => {
    const found = new Map<number, { parent: number; state: string; name: string }>();
    for (const pid of readdirSync("/proc").filter((name) => /^\d+$/.test(name)))
      try {
        const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
        const end = stat.lastIndexOf(")");
        const [state, parent] = stat.slice(end + 2).split(" ");
        const name = stat.slice(stat.indexOf("(") + 1, end);
        found.set(Number(pid), { parent: Number(parent), state, name });
      } catch {}
    const tree = [top];
    for (const pid of tree)
      for (const [child, { parent }] of found) if (parent === pid) tree.push(child);
    return tree.flatMap((pid) => {
      const { state = "X", name = "" } = found.get(pid) ?? {};
      if (state === "T") stopped.add(pid);
      return "TZX".includes(state) ? [] : [{ pid, name }];
    });
  };
  let left = running();
  for (let tries = 0; left.length > 0 && tries < 100; tries++) {
    for (const { pid } of left)
      try {
        process.kill(pid, "SIGSTOP");
      } catch {}
    Bun.sleepSync(50);
    left = running();
  }
  console.log(JSON.stringify({ stopped: stopped.size, left }));
}
function pausing(top: number): string {
  return `(${pauseTree})(${top})`;
}
type Paused = { stopped: number; left: { pid: number; name: string }[] };
function pausedOf({ stopped, left }: Paused): number {
  if (stopped === 0 || left.length > 0)
    throw new Error(
      `not each process of the pod is paused: ${left.map(({ pid, name }) => `${pid} (${name})`).join(", ") || "none was found"}`
    );
  return stopped;
}

async function restart(issue: string, token: string, generation: number) {
  const until = Date.now() + turnWait;
  const { claims, pods } = await agentsOf(issue);
  const claim = claims.find((each) => each.token === token);
  if (!claim) throw new Error(`${issue} has no agent ${token}`);
  const pod = pods.find(({ uid }) => uid === claim.locator?.sandbox?.podUid);
  const program = (pod ? await programsOf(pod) : []).find(
    (each) => each.agent === slotOf(claim, issue) && each.generation === generation
  );
  if (!pod || !program) throw new NothingEnded(`start ${generation} of ${token} does not run`);
  const pids = program.pids.join(" ");
  const only = claim.role === "controller" ? [] : ["--issue", issue];
  const inTurn = async () => {
    const now = (await claimsOf(...only)).find((each) => each.token === token);
    if (now?.generation !== generation) throw new NothingEnded(`${token} has another start by now`);
    return now.inTurn;
  };
  while (Date.now() < until) {
    if (await inTurn()) {
      await Bun.sleep(200);
      continue;
    }
    let ends = false;
    try {
      await inPod(pod, "sh", "-c", freeze(pids));
      ends = !(await inTurn());
    } finally {
      await inPod(pod, "sh", "-c", ends ? `kill -KILL ${pids}` : `kill -CONT ${pids} || true`);
    }
    if (ends) return;
  }
  throw new NothingEnded(`${token} is still in its turn`);
}

type SavedReport = { attempt: string; launch: number; answer: string | null };
function readOlderReports(root: string) {
  const { Database } = require("bun:sqlite") as typeof import("bun:sqlite");
  const files = new Bun.Glob("*/dispatch/sessions/*/legion-task-reports.sqlite");
  const found = [];
  for (const file of files.scanSync({ cwd: root, absolute: true })) {
    const store = new Database(file, { readonly: true });
    store.run("PRAGMA busy_timeout = 5000");
    const rows = store.query(`select identity, 'refused' as answer from refused_reports
      union all select identity, 'settled' from settled_reports
      union all select identity, null from pending_reports`);
    found.push(...rows.all());
    store.close();
  }
  console.log(JSON.stringify(found));
}
function olderReports(text: string): SavedReport[] {
  const rows = JSON.parse(text) as { identity: string; answer: string | null }[];
  return rows.map(({ identity, answer }) => {
    const [, , run, launch] = JSON.parse(identity);
    return { attempt: run.toLowerCase(), launch, answer };
  });
}
async function reportsOf(issue: string): Promise<SavedReport[] | null> {
  const pod = await podOf(issue);
  if (!pod) return null;
  const [files, older] = await Promise.all([
    filesOf(pod, findSaved),
    inPod(pod, "bun", "-e", `(${readOlderReports})(${JSON.stringify(stateDir)})`),
  ]);
  const { reports } = savedIn(files);
  return [
    ...reports.map(({ attempt, launch, answer }) => ({ attempt, launch, answer })),
    ...olderReports(older),
  ];
}

function recordsIn(files: [string, string][]) {
  const textOf = (what: string, named: RegExp) => {
    const found = files.filter(([path]) => named.test(path));
    if (found.length === 0) throw new Error(`the disk has no ${what}`);
    return found.map(([, text]) => `${text.trimEnd()}\n`).join("");
  };
  return {
    older:
      textOf("saved conversation", /\/claude\/projects\/.*\.jsonl$/) +
      textOf("record file of the older plugin", /\/envoy-host-records-[^/]*\.ndjson$/),
    launcher: textOf("journal of the launcher", /\/agent\/journal\/state\.json$/),
  };
}
async function recordsOf(issue: string, token: string) {
  const claim = (await claimsOf("--issue", issue)).find((each) => each.token === token);
  const slot = claim && slotOf(claim, issue);
  if (!slot) throw new Error(`${issue} has no agent ${token}`);
  const where = `'./${slot}/claude' './${slot}/agent/journal'`;
  const named = ["-path '*/projects/*.jsonl'", "-name 'envoy-host-records-*.ndjson'"];
  const find = `find ${where} -type f \\( ${named.join(" -o ")} -o -name state.json \\)`;
  return recordsIn(await filesOf(await needPod(issue), find));
}

function searchOf(sha: string, places: string[]): string {
  return `found=''
    for o in $(find ${places.join(" ")} -maxdepth 7 -name objects -type d -not -path '*/node_modules/*' 2>/dev/null); do
      git -c safe.directory='*' --git-dir "\${o%/objects}" rev-parse --git-dir >/dev/null || continue
      found=yes
      look() { GIT_NO_LAZY_FETCH=1 git -c safe.directory='*' --git-dir "\${o%/objects}" cat-file "$1" '${sha}' 2>/dev/null; }
      if [ "$(look -t)" = commit ]; then echo held; exit; fi
      code=0; look -e || code=$?
      [ "$code" = 1 ] || exit 1
    done
    [ -n "$found" ] || exit 1
    echo absent`;
}
async function commitOf(issue: string, sha: string) {
  if (!/^[0-9a-f]{40}$/.test(sha)) throw new Error("commit wants the 40 characters of its ID");
  const pod = await needPod(issue);
  const said = (await inPod(pod, "sh", "-c", searchOf(sha, repositories))).trim();
  return { pod: pod.uid, held: said === "held" };
}

type Part = {
  type?: string;
  id?: string;
  text?: string;
  name?: string;
  tool_use_id?: string;
  input?: unknown;
  content?: string | { text?: string }[];
};
type Entry = {
  type?: string;
  uuid?: string;
  timestamp?: string;
  isSidechain?: boolean;
  message?: { content?: string | Part[] };
  attachment?: { prompt?: string | Part[] };
};
function entryOf(line: string): Entry | undefined {
  try {
    return JSON.parse(line);
  } catch {
    return undefined;
  }
}

type Line = {
  at: number | null;
  id: string;
  kind: "message" | "call" | "result" | "answer";
  name: string;
  text: string;
};
function conversationIn(files: [string, string][]): Line[] {
  const known = new Set<string>();
  const tools = new Map<string, string>();
  const lines: Line[] = [];
  for (const entry of files.flatMap(([, text]) => text.split("\n").map(entryOf))) {
    if (!entry?.uuid || known.has(entry.uuid) || entry.isSidechain) continue;
    known.add(entry.uuid);
    const at = entry.timestamp ? Date.parse(entry.timestamp) / 1000 : null;
    const content = entry.message?.content ?? entry.attachment?.prompt ?? [];
    for (const part of typeof content === "string" ? [{ text: content }] : (content as Part[])) {
      if (part.type === "tool_use") {
        const id = part.id ?? "";
        tools.set(id, part.name ?? "");
        const text = JSON.stringify(part.input ?? {});
        lines.push({ at, id, kind: "call", name: part.name ?? "", text });
      } else if (part.type === "tool_result") {
        const id = part.tool_use_id ?? "";
        const said = part.content ?? [];
        const text =
          typeof said === "string" ? said : said.map((piece) => piece.text ?? "").join("\n");
        lines.push({ at, id, kind: "result", name: tools.get(id) ?? "", text });
      } else if (part.text !== undefined) {
        const kind = entry.type === "assistant" ? "answer" : "message";
        lines.push({ at, id: entry.uuid, kind, name: "", text: part.text });
      }
    }
  }
  return lines;
}

type RolloutRow = {
  timestamp?: string;
  type?: string;
  payload?: {
    type?: string;
    id?: string;
    role?: string;
    name?: string;
    call_id?: string;
    arguments?: string;
    input?: string;
    output?: unknown;
    message?: string;
    content?: { text?: unknown }[];
    action?: Record<string, unknown>;
  };
};
function wordsIn(said: unknown): string {
  if (typeof said === "string") return said;
  if (Array.isArray(said))
    return said.flatMap((part) => (typeof part?.text === "string" ? part.text : [])).join("\n");
  if (typeof said === "object" && said !== null && "content" in said) return wordsIn(said.content);
  return said === undefined ? "" : JSON.stringify(said);
}
function commandIn(words: unknown): string | undefined {
  if (typeof words === "string") return words;
  if (!Array.isArray(words)) return;
  const [shell, flag, script] = words.map(String);
  const wrapped = words.length === 3 && /(^|\/)(ba|z)?sh$/.test(shell) && /^-l?c$/.test(flag);
  return wrapped ? script : words.join(" ");
}
<<<<<<< a41fe74f0507f8e1e2c7833fd7ecb3edd13d9178
=======
function scriptCommandsIn(script: unknown): string | undefined {
  if (typeof script !== "string") return;
  const found = [
    ...script.matchAll(/tools\.exec_command\(\s*\{[^\n]*?\bcmd"?\s*:\s*("(?:[^"\\\n]|\\.)*")/g),
  ].flatMap(([, words]) => {
    try {
      return [JSON.parse(words) as string];
    } catch {
      return [];
    }
  });
  return found.length > 0 ? found.join("\n") : undefined;
}
>>>>>>> e36598895be5
function rolloutIn(text: string): Line[] {
  const tools = new Map<string, string>();
  return text.split("\n").flatMap((line, row): Line[] => {
    const { timestamp, type, payload: item } = (entryOf(line) ?? {}) as RolloutRow;
    if (!item) return [];
    const at = timestamp ? Date.parse(timestamp) / 1000 : null;
    const id = item.call_id ?? item.id ?? `row-${row}`;
    if (type === "event_msg" && item.type === "error")
      return [{ at, id, kind: "answer", name: "", text: `API Error: ${item.message ?? ""}` }];
    if (type !== "response_item") return [];
    if (item.type === "message") {
      const text = wordsIn(item.content);
      if (item.role === "assistant") return [{ at, id, kind: "answer", name: "", text }];
      return [
        { at, id, kind: "message", name: item.role === "user" ? "" : (item.role ?? ""), text },
      ];
    }
    if (item.type === "function_call_output" || item.type === "custom_tool_call_output")
      return [{ at, id, kind: "result", name: tools.get(id) ?? "", text: wordsIn(item.output) }];
    if (!["function_call", "custom_tool_call", "local_shell_call"].includes(item.type ?? ""))
      return [];
    const name = item.name ?? (item.type === "local_shell_call" ? "local_shell" : "");
    tools.set(id, name);
    let given: Record<string, unknown> = { ...item.action };
    if (item.type === "custom_tool_call") given = { input: item.input };
    if (item.type === "function_call")
      try {
        given = JSON.parse(item.arguments ?? "{}");
      } catch {
        given = { arguments: item.arguments };
      }
<<<<<<< a41fe74f0507f8e1e2c7833fd7ecb3edd13d9178
    const command = commandIn(given.cmd ?? given.command);
=======
    const command = commandIn(given.cmd ?? given.command) ?? scriptCommandsIn(given.input);
>>>>>>> e36598895be5
    const said = command === undefined ? given : { ...given, command };
    return [{ at, id, kind: "call", name, text: JSON.stringify(said) }];
  });
}

async function readStored(sessions: string[]) {
  let sql: InstanceType<typeof Bun.SQL> | undefined;
  const named = (text: string) => {
    for (const line of text.split("\n", 2))
      try {
        const { type, id } = JSON.parse(line);
        if (type === "session") return String(id).toLowerCase();
        if (type !== "title") return;
      } catch {
        return;
      }
  };
  try {
    const database = new Bun.SQL(sessionsDatabase(), { max: 1 });
    sql = database;
    const textOf = async (session: string, files: { path: string }[]) => {
      for (const { path } of files) {
        const [row] = await database`select f.content || coalesce((
            select string_agg(p.content, '' order by p.start_offset)
            from public.omp_session_files_parts p where p.path = f.path), '') as text
          from public.omp_session_files f where f.path = ${path}`;
        if (row && named(row.text) === session) return row.text;
      }
    };
    const texts = [];
    for (const session of sessions.map((each) => each.toLowerCase())) {
      const name = `_${session}.jsonl`;
      const text =
        (await textOf(
          session,
          await sql`select path from public.omp_session_files_ids i
            join public.omp_session_files f using (path)
            where i.session_id = ${session} order by f.mtime_ms desc, path`
        )) ??
        (await textOf(
          session,
          await sql`select path from public.omp_session_files
            where right(path, ${name.length}) = ${name} order by mtime_ms desc, path`
        ));
      if (text) texts.push(text);
    }
    console.log(JSON.stringify(texts));
  } catch (error) {
    const { code, message } = error as { code?: unknown; message: string };
    const why = message.startsWith("no process names") ? message : code;
    throw new Error(`the database of the conversations gives no answer: ${why}`);
  } finally {
    await sql?.close();
  }
}

type Row = {
  type?: string;
  id?: string;
  copyOf?: string;
  timestamp?: string;
  customType?: string;
  attribution?: string;
  content?: string | RowPart[];
  message?: {
    role?: string;
    attribution?: string;
    toolCallId?: string;
    toolName?: string;
    stopReason?: string;
    errorStatus?: number;
    errorMessage?: string;
    content?: string | RowPart[];
  };
};
type RowPart = { type?: string; id?: string; name?: string; text?: string; arguments?: unknown };
function inOrder(sessions: Line[][]): Line[] {
  return sessions
    .flatMap((lines) => {
      let latest = 0;
      return lines.map((line) => {
        latest = Math.max(latest, line.at ?? 0);
        return { line, at: latest };
      });
    })
    .sort((one, other) => one.at - other.at)
    .map(({ line }) => line);
}
function storedIn(text: string): Line[] {
  const known = new Set<string>();
  const neverRan = new Set<string>();
  const partsOf = (content: string | RowPart[] = []) =>
    typeof content === "string" ? [{ type: "text", text: content }] : content;
  return text
    .split("\n")
    .map((line) => entryOf(line) as Row | undefined)
    .flatMap((row): Line[] => {
      const id = row?.copyOf ?? row?.id;
      if (!row || !id || known.has(id)) return [];
      const said = row.type === "message" ? row.message : undefined;
      if (!said && row.type !== "custom_message") return [];
      known.add(id);
      const at = row.timestamp ? Date.parse(row.timestamp) / 1000 : null;
      const parts: RowPart[] = partsOf(said ? said.content : row.content);
      const words = parts.filter(({ type }) => type === "text").map(({ text }) => text ?? "");
      const lines = (kind: Line["kind"], name: string, texts: string[]) =>
        texts.map((text) => ({ at, id, kind, name, text }));
      if (said?.role === "toolResult") {
        const call = said.toolCallId ?? "";
        if (neverRan.has(call)) return [];
        const text = words.join("\n");
        return [{ at, id: call, kind: "result", name: said.toolName ?? "", text }];
      }
      if (said?.role !== "assistant") {
        const kind = said ? (said.role ?? "") : (row.customType ?? "custom");
        const by = (said ?? row).attribution ?? (kind === "user" ? "user" : "");
        return lines("message", by === "user" ? "" : kind === "user" ? by : kind, words);
      }
      if (said.stopReason === "error" || said.stopReason === "aborted") {
        for (const part of parts) if (part.type === "toolCall") neverRan.add(part.id ?? "");
        const why = [said.errorStatus, said.errorMessage].filter(Boolean).join(" ");
        return said.stopReason === "error" ? lines("answer", "", [`API Error: ${why}`]) : [];
      }
      return parts.flatMap((part): Line[] => {
        if (part.type === "text") return lines("answer", "", [part.text ?? ""]);
        if (part.type !== "toolCall") return [];
        const text = JSON.stringify(part.arguments ?? {});
        return [{ at, id: part.id ?? "", kind: "call", name: part.name ?? "", text }];
      });
    });
}

type Deployment = {
  metadata: { generation?: number };
  spec: {
    replicas?: number;
    selector: { matchLabels: Record<string, string> };
    template?: {
      spec?: {
        containers: { volumeMounts?: { name: string; mountPath: string }[] }[];
        volumes?: { name: string; configMap?: { name: string } }[];
      };
    };
  };
  status?: {
    observedGeneration?: number;
    replicas?: number;
    updatedReplicas?: number;
    availableReplicas?: number;
  };
};
function serves({ metadata, spec, status }: Deployment): boolean {
  const want = spec.replicas ?? 1;
  return (
    want > 0 &&
    (status?.observedGeneration ?? 0) >= (metadata.generation ?? 0) &&
    [status?.replicas, status?.updatedReplicas, status?.availableReplicas].every((n) => n === want)
  );
}

function daemonName(): string {
  return `deployment/${required("AGENT_STAGING_DAEMON")}`;
}
async function deploymentOfDaemon(): Promise<Deployment> {
  return JSON.parse(await kubectl("get", daemonName(), "--output", "json"));
}
function selectorOf({ spec }: Deployment): string {
  return Object.entries(spec.selector.matchLabels)
    .map(([label, value]) => `${label}=${value}`)
    .join(",");
}

async function turnDaemon(word: string) {
  const patch = (change: unknown) =>
    kubectl("patch", daemonName(), "--patch", JSON.stringify(change));
  const annotations = { "agent-staging/restarted": new Date().toISOString() };
  if (word === "stop") await patch({ spec: { replicas: 0 } });
  else if (word === "start") await patch({ spec: { replicas: 1 } });
  else if (word === "restart")
    await patch({ spec: { replicas: 1, template: { metadata: { annotations } } } });
  else throw new Error(`the daemon has no order ${word}`);
  const selector = selectorOf(await deploymentOfDaemon());
  const until = Date.now() + 10 * 60 * 1000;
  const done = async () =>
    word === "stop" ? (await podsWith(selector)).length === 0 : serves(await deploymentOfDaemon());
  while (!(await done())) {
    if (Date.now() > until) throw new Error(`the daemon did not ${word} within 10 minutes`);
    await Bun.sleep(1000);
  }
}

function withoutSecrets(settings: unknown): unknown {
  return JSON.parse(
    JSON.stringify(settings, (name, value) =>
      /dsn|url|secret|token|password|key|seed|credential/i.test(name) ? undefined : value
    )
  );
}

async function settingOfDaemon(): Promise<unknown> {
  const script = `${findConfig}; cat "$f"`;
  const text = await kubectl("exec", daemonName(), "--", "sh", "-c", script);
  return withoutSecrets(Bun.YAML.parse(text));
}

function linesIn(log: string[]): Record<string, unknown>[] {
  return log.flatMap((line) => {
    try {
      return [JSON.parse(line)];
    } catch {
      return [];
    }
  });
}
async function logOf(issue: string): Promise<unknown[]> {
  const pod = await podOf(issue);
  const log = (await kubectl("logs", daemonName(), "--since=3h")).split("\n");
  return linesIn(log.filter((line) => names(issue, line) || (pod && line.includes(pod.uid))));
}

const rolesLine = "taskway: the launcher runs the program of these roles";
function rolesRead(log: Record<string, unknown>[]): unknown {
  const from = log.findIndex(
    ({ msg, stage }) => msg === "legion workflow boot stage" && stage === "config"
  );
  const to = log.findIndex(({ msg }, at) => at > from && msg === "legion daemon started");
  if (from < 0 || to < 0) return null;
  const named = log.slice(from, to).find(({ msg }) => `${msg}`.startsWith(rolesLine));
  return named?.roles ?? [];
}
async function daemonNow() {
  const pods = await podsWith(selectorOf(await deploymentOfDaemon()));
  const [pod, ...others] = pods.filter(({ live }) => live);
  if (!pod) throw new Error("the project has no daemon now");
  if (others.length > 0) throw new Error("the project has more than one daemon now");
  const log = (await kubectl("logs", pod.name, "--limit-bytes=4000000")).split("\n");
  return { start: `${pod.uid}/${pod.starts}`, roles: rolesRead(linesIn(log)) };
}

type ConfigMap = {
  metadata: {
    name: string;
    managedFields?: {
      manager: string;
      operation: string;
      fieldsV1?: Record<string, Record<string, unknown>>;
    }[];
  };
  data: Record<string, string>;
};
async function configOfDaemon(): Promise<ConfigMap> {
  const pod = (await deploymentOfDaemon()).spec.template?.spec;
  const mount = pod?.containers
    .flatMap(({ volumeMounts }) => volumeMounts ?? [])
    .find(({ mountPath }) => mountPath === configDir);
  const name = pod?.volumes?.find((volume) => volume.name === mount?.name)?.configMap?.name;
  if (!name) throw new Error(`the daemon mounts no ConfigMap at ${configDir}`);
  const shown = ["--output", "json", "--show-managed-fields"];
  return JSON.parse(await kubectl("get", "configmap", name, ...shown));
}

type Config = { acp_roles?: string[] | null; worker_backends?: Record<string, string> };
function rolesIn(text: string): string[] {
  return (Bun.YAML.parse(text) as Config).acp_roles ?? [];
}

function immovable(text: string, roles: string[]): string[] {
  const { worker_backends: programs = {} } = Bun.YAML.parse(text) as Config;
  return roles.filter((role) => !["claude", "omp"].includes(programs[role] ?? "omp"));
}

const ownLine = " # agent-staging";
function withRoles(text: string, roles: string[]): string {
  const other = immovable(text, roles);
  if (other.length > 0)
    throw new Error(
      `the launcher cannot run the program of ${other.join(", ")}, so it cannot move`
    );
  const line = `acp_roles: [${roles.join(", ")}]`;
  const [there] = /^acp_roles:.*\n/m.exec(text) ?? [];
  const added = there === undefined || there.endsWith(`${ownLine}\n`);
  const own = roles.length > 0 ? `${line}${ownLine}\n` : "";
  const next =
    there === undefined ? text + own : text.replace(there, () => (added ? own : `${line}\n`));
  if (JSON.stringify(rolesIn(next)) !== JSON.stringify(roles))
    throw new Error(`acp_roles cannot be written into ${configKey}`);
  return next;
}

function changed(map: ConfigMap, roles: string[]): { manager: string; map: ConfigMap } {
  const { managedFields = [], ...metadata } = map.metadata;
  const [manager, ...others] = managedFields
    .filter((each) => each.operation === "Apply" && each.fieldsV1?.["f:data"]?.[`f:${configKey}`])
    .map((each) => each.manager);
  if (!manager || others.length > 0)
    throw new Error(`${metadata.name} has no single owner that applies ${configKey}`);
  const data = { ...map.data, [configKey]: withRoles(map.data[configKey], roles) };
  return { manager, map: { ...map, metadata, data } };
}

async function loseTasks(issue: string, database: string) {
  const sql = new Bun.SQL(database, { max: 1 });
  try {
    const [row] = await sql`select public.agent_report_lose_task(${issue}) as lost`;
    if (!(Number(row?.lost) > 0)) throw new Error(`${issue} has no open launch that can be lost`);
  } finally {
    await sql.close();
  }
}

async function setRoles(roles: string[], lose?: string) {
  const database = lose && readFileSync(required("AGENT_STAGING_DATABASE"), "utf8").trim();
  if (database === "") throw new Error("AGENT_STAGING_DATABASE names an empty file");
  const { manager, map } = changed(await configOfDaemon(), roles);
  const how = ["--server-side", "--force-conflicts", "--field-manager", manager];
  await kubectlWith(JSON.stringify(map), "apply", ...how, "--filename", "-");
  if ((await configOfDaemon()).data[configKey] !== map.data[configKey])
    throw new Error(`${map.metadata.name} does not have what was written`);
  if (!lose || !database) return turnDaemon("restart");
  try {
    await turnDaemon("stop");
    await loseTasks(lose, database);
  } finally {
    await turnDaemon("start");
  }
}

async function readOf(issue: string, what: string, role: string): Promise<unknown> {
  switch (what) {
    case "work":
      return workOf(issue);
    case "pod": {
      const pod = await podOf(issue);
      if (!pod) return null;
      const { name, uid, node, phase, ready, restarts } = pod;
      return { name, uid, node, phase, ready, restarts };
    }
    case "pods":
      return (await itemsWith(`legion.dev/issue=${issue}`)).map(lookAt);
    case "claims":
      return (await claimsOf("--issue", issue)).map(claimSaid);
    case "agents": {
      const [pod, work] = await Promise.all([podOf(issue), workOf(issue)]);
      if (!pod) return [];
      const processes = processesIn(await inPod(pod, "bun", "-e", listing));
      const hidden = processes.find((each) => each.hidden);
      if (hidden)
        throw new Error(`nobody can read whose process ${hidden.pid} (${hidden.name}) is`);
      return (await runningIn(issue, work, processes)).map(({ slot: _slot, ...each }) => ({
        ...each,
        conversation: sessionOf(work, each.agent),
      }));
    }
    case "conversation": {
      const [pod, work] = await Promise.all([needPod(issue), workOf(issue)]);
      const agents = agentsIn(work, role);
<<<<<<< a41fe74f0507f8e1e2c7833fd7ecb3edd13d9178
=======
      const paths = agents.flatMap((key) => [
        `-path './${key}/claude/projects/*.jsonl'`,
        `-path './${key}/codex/sessions/*/rollout-*.jsonl'`,
      ]);
      const found = await filesOf(pod, `find . \\( ${paths.join(" -o ")} \\) -type f`);
      const ofCodex = ([path]: [string, string]) => path.includes("/codex/sessions/");
      const files = found.filter((each) => !ofCodex(each));
>>>>>>> e36598895be5
      const { all, runs } = sessionsOf(work, agents);
      const found = await filesOf(pod, talksOf(agents, all));
      const ofCodex = ([path]: [string, string]) => path.includes("/codex/sessions/");
      const files = found.filter((each) => !ofCodex(each));
      const claimed = runs
        ? []
        : await claimsOf("--issue", issue).then(
            (claims) => claimedBy(claims, issue, role),
            (error) => {
              if (all.length === 0) throw error;
              return [];
            }
          );
      const sessions = [...new Set([...all, ...claimed])];
      const rollouts = found.filter(
        (each) => ofCodex(each) && sessions.some((session) => each[0].endsWith(`-${session}.jsonl`))
      );
      const missing = sessions.filter(
        (session) =>
          !files.some(([path]) => path.endsWith(`/${session}.jsonl`)) &&
          !rollouts.some(([path]) => path.endsWith(`-${session}.jsonl`))
      );
      const read = `${sessionsDatabase}\nawait (${readStored})(${JSON.stringify(missing)})`;
      const stored: string[] =
        missing.length === 0
          ? []
          : await inPod(pod, "bun", "-e", read).then(JSON.parse, (error) => {
              const onDisk = files.length + rollouts.length > 0;
              if (onDisk && `${error}`.includes("no process names the database")) return [];
              throw error;
            });
      if (files.length + rollouts.length + stored.length === 0)
        throw new Error(
          `no conversation of the ${role} is on the disk (Claude Code, Codex) or in the database (Oh My Pi)`
        );
      if (stored.length + rollouts.length === 0) return conversationIn(files);
      const talks = [...rollouts.map(([, text]) => rolloutIn(text)), ...stored.map(storedIn)];
      return inOrder([conversationIn(files), ...talks]);
    }
    case "saved": {
      const pod = await podOf(issue);
      if (!pod) return { pod: null, reports: [], waits: [] };
      return {
        pod: pod.uid,
        ...savedIn(await filesOf(pod, findSaved)),
      };
    }
    case "sent":
    case "published":
      return ask({ verb: what, issue });
    case "log":
      return logOf(issue);
    case "setting":
      return settingOfDaemon();
    case "starts":
      return startsOf(issue);
    case "reports":
      return reportsOf(issue);
    case "daemon":
      return daemonNow();
    case "daemon-pods":
      return (await podsWith(selectorOf(await deploymentOfDaemon())))
        .filter(({ live }) => live)
        .map(({ uid }) => uid);
    case "records":
      return recordsOf(issue, role);
    case "commit":
      return commitOf(issue, role);
    default:
      throw new Error(`there is no reading ${what}`);
  }
}

async function holderOf(issue: string, role: string): Promise<string | undefined> {
  const claims = await claimsOf("--issue", issue);
  return claims.find((each) => slotOf(each, issue) === role)?.session;
}

async function say(issue: string, text: string, role: string) {
  const work = await workOf(issue);
  const to =
    agentsIn(work, role)
      .map((agent) => sessionOf(work, agent))
      .findLast((session) => session !== null) ?? (await holderOf(issue, role));
  if (!to || text === "") throw new Error(`there is no session of the ${role}, or no text for it`);
  await dispatch("comment", "--issue", issue, "--body", text, "--mention", `session:${to}`);
}

async function kill(issue: string, who: string, role: string): Promise<unknown> {
  const pod = await needPod(issue);
  const processes = processesIn(await inPod(pod, "bun", "-e", listing));
  let signal = "KILL";
  let pids: number[] = [];
  if (who === "agent") {
    const keys = agentsIn(await workOf(issue), role);
    pids = programsIn(processes)
      .filter((each) => keys.includes(each.agent))
      .flatMap((each) => each.pids);
  } else if (who === "envoy-agent") {
    pids = processes.filter(({ name }) => name === "envoy-agent").map(({ pid }) => pid);
    if (pids.length > 1)
      pids = processes
        .filter((each) => each.name === "envoy-agent" && each.role === role)
        .map(({ pid }) => pid);
  } else if (who === "launcher") {
    signal = "ABRT";
    pids = processes
      .filter(({ name, word }) => name === "legion" && word === "launcher")
      .map(({ pid }) => pid);
  } else throw new Error(`nobody is called ${who}`);
  if (pids.length === 0) throw new Error(`no ${who} runs`);
  await inPod(pod, "sh", "-c", `kill -${signal} ${pids.join(" ")}`);
  return pids;
}

function orderOf(issue: string, words: string[], options: Record<string, string>): Order {
  const [door, action = "", ...rest] = words;
  const [, name, value] =
    /^(count|lose-answer|lose|hold|late|refuse|delay(?=:[1-9])|status(?=:[45]\d\d$))(?::(\d+))?$/.exec(
      action
    ) ?? [];
  if (!doors.includes(door as Door) || !name || rest.length > 0)
    throw new Error(`no fault is called ${words.join(" ")}`);
  const { from, match, body, answer, times = "0", instead = issue } = options;
  if (from !== undefined && from !== "pod" && from !== "daemon")
    throw new Error("--from is pod or daemon");
  if (!/^\d+$/.test(times)) throw new Error("--times is a number");
  if (instead !== issue && instead !== nobody) throw new Error(`--instead is ${nobody} alone`);
  if (
    streams.includes(door as Door) &&
    (!["count", "refuse"].includes(name) || from || match || body)
  )
    throw new Error(
      `the door ${door} takes count and refuse alone, without --from, --match or --body`
    );
  if (name === "late" && door !== "envoy") throw new Error("the door envoy alone takes late");
  if (door === "nats" ? !["count", "hold", "lose", "refuse"].includes(name) : name === "lose")
    throw new Error("the door nats takes count, hold, lose and refuse, and it alone takes lose");
  if (door === "nats" && (from || (name === "refuse" && (match || body))))
    throw new Error("the door nats takes no --from, and no --match or --body with refuse");
  if (answer !== undefined && (name !== "count" || door === "nats"))
    throw new Error("--answer goes with count alone, and not at the door nats");
  for (const pattern of [match, body, answer]) if (pattern) new RegExp(pattern);
  return {
    owner: issue,
    issue: instead,
    door: door as Door,
    action: name as Action,
    value: Number(value ?? 0),
    from,
    match,
    body,
    answer,
    times: Number(times),
  };
}

const issuePattern = /^[A-Z][A-Z0-9]{0,9}-[1-9]\d*$/;
function ofThisRun(issue: string) {
  if (!issuePattern.test(issue)) throw new Error(`${issue} is no issue`);
  const mode = targetMode();
  const made = manifest();
  if (made.issue !== issue || made.target?.mode !== mode)
    throw new Error(`${issue} is not the issue of this run on ${mode}`);
  dispatchURL();
}

async function call(argv: string[]): Promise<unknown> {
  const option = { type: "string" } as const;
  const { values, positionals } = parseArgs({
    args: argv,
    allowPositionals: true,
    options: {
      from: option,
      match: option,
      body: option,
      answer: option,
      times: option,
      instead: option,
      lose: option,
    },
  });
  const [verb, issue, ...words] = positionals;
  if (!issue) throw new Error(usage);
  if (verb === "project") {
    const [order, ...roles] = words;
    const orders = [undefined, "set", "immovable"];
    if (issue !== "roles" || !orders.includes(order)) throw new Error(usage);
    if (values.lose !== undefined) {
      if (order !== "set") throw new Error(usage);
      ofThisRun(values.lose);
    }
    await ask({ verb: "about", issue: nobody });
    if (order === "set") return setRoles(roles, values.lose);
    const text = (await configOfDaemon()).data[configKey];
    return order === "immovable" ? immovable(text, roles) : rolesIn(text);
  }
  ofThisRun(issue);
  switch (verb) {
    case "on":
      await ask({ verb, issue, order: orderOf(issue, words, values as Record<string, string>) });
      return;
    case "off":
      if (words[0] && ![...doors, ...actions].some((one) => one === words[0]))
        throw new Error(usage);
      await ask({ verb, issue, only: words[0] });
      return;
    case "met":
      return ask({ verb, issue });
    case "do": {
      await ask({ verb: "about", issue });
      const [what, who = "", role = "implementer"] = words;
      if (what === "kill") return kill(issue, who, role);
      if (what === "say") return say(issue, who, role);
      if (what === "daemon" && (who === "pause" || who === "resume")) {
        const reason =
          who === "pause" ? ["--reason", `a run of agent-staging.ts for ${issue}`] : [];
        await operator("project", who, ...reason);
        return;
      }
      if (what === "daemon") return turnDaemon(who);
      if (what === "lose-saved") return loseSaved(issue);
      if (what === "copy-saved") return JSON.parse(await copySaved(issue, who, role));
      if (what === "restart") {
        if (!/^[1-9]\d*$/.test(role)) throw new Error("restart wants the number of a start");
        return restart(issue, who, Number(role));
      }
      if (what === "pause-pod")
        return pausedOf(JSON.parse(await inPod(await needPod(issue), "bun", "-e", pausing(1))));
      if (what !== "end-pod" && what !== "lose-pod") throw new Error(`nothing is called ${what}`);
      const at = what === "lose-pod" ? ["--grace-period=0", "--force"] : [];
      await kubectl("delete", "pod", (await needPod(issue)).name, "--wait=false", ...at);
      return;
    }
    case "read":
      await ask({ verb: "about", issue });
      return readOf(issue, words[0] ?? "", words[1] ?? "implementer");
    default:
      throw new Error(usage);
  }
}

async function selfTest() {
  let faults = 0;
  const same = (what: string, got: unknown, want: unknown) => {
    if (JSON.stringify(got) === JSON.stringify(want)) return;
    faults++;
    console.error("FAIL self-test", what, "got", JSON.stringify(got), "want", JSON.stringify(want));
  };

  const report = { method: "PUT", path: "/api/v2/issues/T-1/runs/r/reports", body: "{}" };
  const seen = (more: Partial<Seen>): Seen => ({ door: "dispatch", ...report, ...more });
  const order = (words: string, options: Record<string, string> = {}) =>
    orderOf("T-1", words.split(" "), options);
  const rows: [string, Order, Seen, boolean][] = [
    ["its pod", order("dispatch refuse"), seen({ path: "/x", pod: "T-1" }), true],
    ["the daemon names it", order("dispatch refuse"), seen({}), true],
    ["in the query", order("dispatch count"), seen({ path: "/x?parent=T-1" }), true],
    ["in the body", order("envoy count"), seen({ door: "envoy", body: '{"i":"T-1"}' }), true],
    ["in a coded path", order("dispatch count"), seen({ path: "/x/%54-1" }), true],
    ["a longer key", order("dispatch count"), seen({ path: "/api/v2/issues/T-12" }), false],
    ["another project", order("dispatch count"), seen({ path: "/api/v2/issues/XT-1" }), false],
    ["a path that is no code", order("dispatch count"), seen({ path: "/%ZZ" }), false],
    ["another door", order("envoy count"), seen({}), false],
    ["pod, from the pod", order("dispatch count", { from: "pod" }), seen({ pod: "T-1" }), true],
    ["pod, from the daemon", order("dispatch count", { from: "pod" }), seen({}), false],
    [
      "daemon, from the pod",
      order("dispatch count", { from: "daemon" }),
      seen({ pod: "T-1" }),
      false,
    ],
    [
      "another pod names it to the model",
      order("model hold"),
      seen({ door: "model", pod: "T-2" }),
      false,
    ],
    ["a match", order("dispatch count", { match: "^PUT .*/reports$" }), seen({}), true],
    [
      "a match in a coded path",
      order("dispatch count", { match: "^PUT /api/v2/issues/T-1/runs/[^/]+/reports$" }),
      seen({ path: "/api/v2/issues/T%2D1/runs/r/report%73" }),
      true,
    ],
    [
      "no match",
      order("dispatch count", { match: "^PUT .*/reports$" }),
      seen({ method: "GET" }),
      false,
    ],
    ["a body", order("dispatch count", { body: "w.rd" }), seen({ body: "a word" }), true],
    ["no body", order("dispatch count", { body: "w.rd" }), seen({}), false],
    [
      "for another issue",
      order("dispatch refuse", { instead: nobody }),
      seen({ pod: "T-1" }),
      false,
    ],
  ];
  for (const [what, fault, request, want] of rows) same(what, meets(fault, request), want);
  for (const words of [
    "dispatch",
    "dispatch delay",
    "dispatch status:200",
    "x refuse",
    "daemon hold",
    "dispatch late",
    "dispatch lose",
    "nats status:500",
    "nats delay:1",
  ])
    try {
      order(words);
      same(`the fault ${words}`, "taken", "refused");
    } catch {}

  const answered = (words: string, options: Record<string, string>) => {
    try {
      return order(words, options) && "taken";
    } catch {
      return "refused";
    }
  };
  same(
    "the options of the door nats, and --answer",
    [
      answered("nats hold", { match: "^MSG ", body: "b", times: "1" }),
      answered("nats count", { from: "daemon" }),
      answered("nats refuse", { body: "b" }),
      answered("nats count", { answer: "a" }),
      answered("dispatch refuse", { answer: "a" }),
      answered("daemon count", { answer: "^" }),
    ],
    ["taken", "refused", "refused", "refused", "refused", "taken"]
  );

  const labelled = (labels: Record<string, string>) =>
    senderOf(podFrom({ metadata: { name: "p", uid: "u", labels } })).issue;
  same(
    "whose pod it is",
    [
      labelled({ "legion.dev/issue": "T-1" }),
      labelled({ "legion.dev/role": "controller" }),
      labelled({ app: "legion-daemon" }),
    ],
    ["T-1", "controller", ""]
  );

  const upstream = http.createServer(async (request, response) => {
    let body = "";
    for await (const chunk of request) body += chunk;
    if (request.url === "/gzip") {
      response.setHeader("content-encoding", "gzip");
      return void response.end(gzipSync("T-1 is in backlog"));
    }
    response.end(`${request.method} ${request.url} ${body}`);
  });
  const echo = net.createServer((socket) => socket.pipe(socket));
  const natsSockets: net.Socket[] = [];
  let toldNats = "";
  const nats = net.createServer((socket) => {
    natsSockets.push(socket);
    socket.on("error", () => {});
    socket.on("data", (data) => {
      toldNats += data;
    });
    socket.write('INFO {"server_id":"s","connect_urls":["10.0.0.9:4222"]}\r\n');
  });
  const listening = async (server: net.Server) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    server.once("listening", resolve);
    if (!server.listening) await promise;
  };
  for (const server of [upstream, echo, nats]) await listening(server.listen(0, "127.0.0.1"));
  const portOf = (server: net.Server) => (server.address() as net.AddressInfo).port;
  const to = (server: net.Server) => new URL(`http://127.0.0.1:${portOf(server)}`);
  let pods = new Map([["127.0.0.1", { name: "pod-1", issue: "T-1" }]]);
  const through = new PassThrough(
    [
      { door: "dispatch", listen: 0, upstream: to(upstream) },
      { door: "envoy", listen: 0, upstream: to(upstream) },
      { door: "daemon", listen: 0, upstream: to(echo) },
      { door: "store", listen: 0, upstream: to(echo) },
      { door: "nats", listen: 0, upstream: to(nats) },
    ],
    async () => pods
  );
  const servers = through.listen();
  for (const server of servers) await listening(server);
  const [dispatchPort, envoyPort, daemonPort, storePort, natsPort] = servers.map(portOf);
  const send = (port: number, path: string, body = "", key = "k") =>
    fetch(`http://127.0.0.1:${port}${path}`, {
      method: "POST",
      body,
      headers: { "idempotency-key": key },
    }).then(
      async (answer) => `${answer.status} ${await answer.text()}`,
      () => "no answer"
    );
  const fault = (words: string, options: Record<string, string> = {}) =>
    through.on(order(words, options));
  same("no fault", await send(dispatchPort, "/a", "b"), "200 POST /a b");
  await fault("dispatch refuse", { match: "/no$" });
  await fault("dispatch count", { body: "word" });
  same("refused", await send(dispatchPort, "/no"), "no answer");
  same("not refused", await send(dispatchPort, "/yes", "word word"), "200 POST /yes word word");
  await send(dispatchPort, "/yes", "word", "l");
  await send(dispatchPort, "/yes", "word", "l");
  same("refused, and counted by both", await send(dispatchPort, "/no", "word", "l"), "no answer");
  const met = () => through.met("T-1").map(({ at: _at, ...one }) => one);
  same("what was met", met(), [
    { door: "dispatch", action: "refuse", requests: 2, most: 0, same: 1 },
    { door: "dispatch", action: "count", requests: 4, most: 2, same: 3 },
  ]);
  const times = through.met("T-1")[1].at;
  same("when it was met", [times.length, Date.now() / 1000 - times[3] < 60], [4, true]);
  through.off("T-2");
  same("the end of another issue's faults", through.met("T-1").length, 2);
  await turn(through, { verb: "off", issue: "T-1", only: "envoy", before: "127.0.0.1" });
  same("the end of the faults of another door", through.met("T-1").length, 2);
  through.off("T-1");
  same(
    "after the end",
    [await send(dispatchPort, "/no"), through.met("T-1")],
    ["200 POST /no ", []]
  );
  await fault("dispatch count", { answer: "in backlog$" });
  await fault("dispatch count", { answer: "nowhere" });
  await fault("dispatch count");
  await fault("dispatch refuse", { match: "/no$" });
  same("a packed answer", await send(dispatchPort, "/gzip"), "200 T-1 is in backlog");
  await send(dispatchPort, "/no");
  await send(dispatchPort, "/yes");
  same(
    "what was answered",
    met().map(({ requests }) => requests),
    [1, 0, 3, 1]
  );
  through.off("T-1", "refuse");
  same(
    "the end of one action",
    met().map(({ action }) => action),
    ["count", "count", "count"]
  );
  through.off("T-1");
  const podOne = pods;
  const daemonRead = { from: "daemon", answer: "in backlog$" };
  pods = new Map([["127.0.0.1", { name: "controller", issue: "controller" }]]);
  await fault("dispatch count", daemonRead);
  await send(dispatchPort, "/gzip");
  same("an answer to the controller", met()[0].requests, 0);
  pods = new Map();
  await fault("dispatch count", daemonRead);
  await send(dispatchPort, "/gzip");
  same(
    "an answer to the daemon",
    met().map(({ requests }) => requests),
    [1, 1]
  );
  pods = podOne;
  through.off("T-1");
  await fault("dispatch lose-answer", { times: "1" });
  same("a lost answer", await send(dispatchPort, "/a"), "no answer");
  same("the second time", await send(dispatchPort, "/a"), "200 POST /a ");
  through.off("T-1");
  await fault("dispatch status:529");
  same("a status", (await send(dispatchPort, "/a")).slice(0, 4), "529 ");
  through.off("T-1");
  await fault("dispatch delay:1");
  const began = Date.now();
  same("a late answer", await send(dispatchPort, "/a"), "200 POST /a ");
  same("how late", Date.now() - began >= 1000, true);
  through.off("T-1");
  await fault("dispatch hold");
  let held = "no answer yet";
  const holding = send(dispatchPort, "/a").then((answer) => {
    held = answer;
  });
  while (through.met("T-1")[0].requests === 0) await Bun.sleep(5);
  await Bun.sleep(50);
  same("held", held, "no answer yet");
  through.off("T-1");
  await holding;
  same("let go", held, "200 POST /a ");
  await fault("dispatch hold");
  const leaving = new AbortController();
  const left = fetch(`http://127.0.0.1:${dispatchPort}/a`, { signal: leaving.signal }).catch(
    () => "gone"
  );
  while (through.faults[0].waiting.size === 0) await Bun.sleep(5);
  leaving.abort();
  same("a client that leaves", await left, "gone");
  for (let n = 0; n < 200 && through.faults[0].waiting.size > 0; n++) await Bun.sleep(5);
  same("who waits after it left", through.faults[0].waiting.size, 0);
  through.faults[0].until = 0;
  through.tick();
  same("a fault that nobody ended", through.faults.length, 0);

  const refusing = { verb: "on", issue: "T-1", order: order("dispatch refuse") };
  same(
    "a fault before another Dispatch",
    await turn(through, { ...refusing, before: "production" }).catch(() => "refused"),
    "refused"
  );
  same("what it left", through.faults.length, 0);
  await turn(through, { ...refusing, before: "127.0.0.1" });
  same("a fault before this one", through.faults.length, 1);
  await turn(through, { verb: "off", issue: "T-1", before: "127.0.0.1" });

  const jwk = { kty: "EC", x: "0123456789abcdef" };
  const proof = `${Buffer.from(JSON.stringify({ jwk })).toString("base64url")}.e30.x`;
  const put = (path: string, key: string, body: unknown, headers: Record<string, string> = {}) =>
    fetch(`http://127.0.0.1:${dispatchPort}/api/v2/issues/${path}`, {
      method: "PUT",
      body: JSON.stringify(body),
      headers: { "idempotency-key": key, ...headers },
    }).then(
      (answer) => answer.text(),
      () => "no answer"
    );
  const waiting = { task_wait: { attempt: "a", launch: 2 } };
  same(
    "a report goes on as it came",
    await put("T-1/runs/a/reports", "r", { launch: 1 }, { dpop: proof }),
    'PUT /api/v2/issues/T-1/runs/a/reports {"launch":1}'
  );
  await fault("dispatch status:529");
  await put("T-1/workflow/waits/w", "w", waiting, { dpop: proof });
  through.off("T-1");
  await put("T-2/runs/b/reports", "s", { launch: 1 });
  await put("T-1/runs/a/launches/1", "x", { launch: 1 });
  await put("T-1/workflow/waits/w/end", "y", waiting);
  await send(dispatchPort, "/api/v2/issues/T-1/runs/a/reports", '{"launch":1}', "z");
  const settled = async () => {
    for (let n = 0; n < 200 && through.sent.some((one) => one.own === null); n++)
      await Bun.sleep(5);
  };
  await settled();
  const pod1 = { from: "pod-1", own: true };
  same(
    "what was sent",
    through.sent.map(({ at: _at, ...one }) => one),
    [
      {
        ...{ issue: "T-1", kind: "report", key: "r", attempt: "a", launch: 1 },
        ...{ run: "0123456789ab", ...pod1, status: 200 },
      },
      {
        ...{ issue: "T-1", kind: "wait", key: "w", attempt: "a", launch: 2 },
        ...{ run: "0123456789ab", ...pod1, status: null },
      },
      {
        ...{ issue: "T-2", kind: "report", key: "s", attempt: "b", launch: 1 },
        ...{ run: null, from: "pod-1", own: false, status: 200 },
      },
    ]
  );
  same(
    "what was sent about one issue",
    ((await turn(through, { verb: "sent", issue: "T-2", before: "127.0.0.1" })) as Sent[]).map(
      ({ key }) => key
    ),
    ["s"]
  );
  const reports = "/api/v2/issues/T-1/runs/a/reports";
  const lastSent = async () => {
    await settled();
    const { key, launch, run, from, own } = through.sent[through.sent.length - 1];
    return { key, launch, run, from, own };
  };
  const pair = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = join(mkdtempSync(join(tmpdir(), "agent-staging-")), "key.pem");
  writeFileSync(pem, pair.privateKey.export({ type: "pkcs8", format: "pem" }));
  const copy = copyBy(`http://127.0.0.1:${dispatchPort}${reports}`, "c", 3, pem);
  const copying = Bun.spawn([process.execPath, "-e", copy], { stdout: "pipe" });
  same("a copy", (await new Response(copying.stdout).text()).trim(), "200");
  const login = pair.publicKey.export({ format: "jwk" }).x?.slice(0, 12);
  same("who sent the copy", await lastSent(), { key: "c", launch: 3, run: login, ...pod1 });
  const known = pods;
  pods = new Map();
  await put("T-1/runs/a/reports", "g", { launch: 1 });
  const gone = { key: "g", launch: 1, run: null, ...pod1 };
  same("a report of a pod that is gone", await lastSent(), gone);
  const stranger = Promise.withResolvers<void>();
  http
    .request({
      ...{ host: "127.0.0.1", port: dispatchPort, localAddress: "127.0.0.2" },
      ...{ method: "PUT", path: reports, headers: { "idempotency-key": "n" } },
    })
    .on("response", (answer) => answer.resume().on("end", stranger.resolve))
    .end('{"launch":1}');
  await stranger.promise;
  const nobodyKnown = { key: "n", launch: 1, run: null, from: null, own: false };
  same("a report from an address that was never a pod", await lastSent(), nobodyKnown);
  pods = known;

  const message = { topic: "to", message: "T-1 waits", payload: '{"launch":2}', dedupe_key: "d" };
  await send(envoyPort, "/v1/messages/publish", JSON.stringify(message));
  await fault("envoy refuse");
  await send(envoyPort, "/v1/messages/publish", JSON.stringify({ ...message, dedupe_key: "e" }));
  const direct = { target_session: "s", message: "T-1", idempotency_key: "f" };
  await send(envoyPort, "/v1/messages/send", JSON.stringify(direct));
  await send(envoyPort, "/healthz", "");
  through.off("T-1");
  same(
    "what was published",
    through.published.map(({ at: _at, ...one }) => one),
    [
      { to: "to", key: "d", text: "T-1 waits", payload: { launch: 2 }, status: 200 },
      { to: "to", key: "e", text: "T-1 waits", payload: { launch: 2 }, status: null },
      { to: "s", key: "f", text: "T-1", payload: null, status: null },
    ]
  );

  const waits = (key: string) => JSON.stringify({ ...direct, idempotency_key: key });
  const told = (key: string) => through.published.find((one) => one.key === key)?.status;
  const reached: string[] = [];
  upstream.on("request", (request) => reached.push(request.url ?? ""));
  await fault("envoy late", { times: "1" });
  same("a late message", await send(envoyPort, "/v1/late", waits("g")), "200 {}");
  same(
    "the one after it",
    await send(envoyPort, "/v1/next", waits("h")),
    `200 POST /v1/next ${waits("h")}`
  );
  same("what came before the end", [reached, told("g"), told("h")], [["/v1/next"], null, 200]);
  through.off("T-1");
  for (let n = 0; n < 200 && told("g") === null; n++) await Bun.sleep(5);
  same("what came late", [reached, told("g")], [["/v1/next", "/v1/late"], 200]);

  let podsRead = Promise.withResolvers<void>();
  const slow = new PassThrough(
    [
      { door: "dispatch", listen: 0, upstream: to(upstream) },
      { door: "store", listen: 0, upstream: to(echo) },
    ],
    () => podsRead.promise.then(() => pods)
  );
  const starting = slow.on(order("dispatch refuse")).catch(() => "ended");
  slow.off("T-1");
  podsRead.resolve();
  same("a fault that ends while it starts", [await starting, slow.faults.length], ["ended", 0]);
  podsRead = Promise.withResolvers<void>();
  podsRead.reject(new Error("no pods"));
  const unread = await slow.on(order("dispatch refuse")).catch(() => "refused");
  same("a fault without the pods", [unread, slow.faults.length], ["refused", 0]);

  const connect = async (localAddress = "127.0.0.1", port = daemonPort) => {
    const socket = net.connect({ port, host: "127.0.0.1", localAddress });
    const answered = Promise.withResolvers<void>();
    const ended = Promise.withResolvers<string>();
    let heard = "";
    socket.on("error", () => {});
    socket.on("data", (data) => {
      heard += data;
      answered.resolve();
    });
    socket.on("close", () => {
      answered.resolve();
      ended.resolve(heard);
    });
    socket.write("hello");
    await answered.promise;
    return { socket, end: ended.promise };
  };
  const first = await connect();
  const neighbour = await connect("127.0.0.2");
  const saving = await connect("127.0.0.1", storePort);
  await fault("daemon refuse");
  same("an open connection is cut", await first.end, "hello");
  same("the cut is counted", through.met("T-1")[0].requests, 1);
  same("another pod's connection", neighbour.socket.destroyed, false);
  same("the pod's connection to another door", saving.socket.destroyed, false);
  neighbour.socket.destroy();
  same("a new one is refused", await (await connect()).end, "");
  await fault("store refuse");
  same("the store's connection is cut", await saving.end, "hello");
  same("the store refuses", await (await connect("127.0.0.1", storePort)).end, "");
  through.off("T-1");
  const last = await connect();
  last.socket.destroy();
  same("a connection after the end", await last.end, "hello");
  await fault("daemon count", { answer: "^" });
  await fault("daemon refuse");
  await connect();
  same("a pod that gets no bytes", met()[0].requests, 0);
  through.off("T-1", "refuse");
  (await connect()).socket.destroy();
  same("a pod that gets bytes again", met()[0].requests, 1);
  through.off("T-1");

  const reads = async (localAddress: string) => {
    const socket = net.connect({ port: natsPort, host: "127.0.0.1", localAddress });
    let heard = "";
    socket.on("error", () => {});
    socket.on("data", (data) => {
      heard += data;
    });
    const { promise: ended, resolve } = Promise.withResolvers<void>();
    socket.on("close", () => resolve());
    const has = async (text: string) => {
      for (let n = 0; n < 200 && !heard.endsWith(text); n++) await Bun.sleep(5);
      const said = heard;
      heard = "";
      return said;
    };
    same("the servers that NATS names", await has("\r\n"), 'INFO {"server_id":"s"}\r\n');
    return { socket, ended, has, from: natsSockets[natsSockets.length - 1] };
  };
  const event = (number: number, text: string, again = 1, issue = "T-1", consumer = "daemon") => {
    const reply = `$JS.ACK._.hash.EVENTS.${consumer}.${again}.${number}.${number}.1.0.x`;
    return `MSG notifications.dispatch.issue.T.${issue}.changed 1${number} ${reply} ${text.length}\r\n${text}\r\n`;
  };
  let broken = "read";
  try {
    framesIn(Buffer.from("HMSG T-1.x 1 -40 -40\r\n"));
  } catch {
    broken = "refused";
  }
  same("a size below zero", broken, "refused");
  const nothing = (number: number) =>
    `HMSG notifications.dispatch.issue.T.T-1.changed 1${number} 81 81\r\nNATS/1.0 408 Request Timeout\r\nNats-Pending-Messages: 1\r\nNats-Pending-Bytes: 0\r\n\r\n\r\n`;
  const acknowledged = (number: number, again = 1) =>
    `PUB $JS.ACK._.hash.EVENTS.daemon.${again}.${number}.${number}.1.0.x 4\r\n+ACK\r\n`;
  const natsHeard = async () => {
    await Bun.sleep(20);
    const said = toldNats;
    toldNats = "";
    return said;
  };
  const daemonReads = await reads("127.0.0.2");
  const podReads = await reads("127.0.0.1");
  const tells = async (text: string, by = daemonReads) => {
    by.from.write(`${text}PING\r\n`);
    return (await by.has("PING\r\n")).replace("PING\r\n", "");
  };
  await fault("nats count", { body: "backlog" });
  await fault("nats lose", { times: "1" });
  const foreign = event(1, "backlog", 1, "T-2");
  same("another issue's message", await tells(foreign), foreign);
  same("the message of an issue's pod", await tells(event(2, "x"), podReads), event(2, "x"));
  const asks = 'PUB $JS.API.CONSUMER.MSG.NEXT.EVENTS.daemon _INBOX.a 11\r\n{"batch":1}\r\n';
  daemonReads.socket.write(asks.slice(0, 62));
  same("half of what the daemon writes", await natsHeard(), "");
  same("a lost message", await tells(event(2, "backlog")), nothing(2));
  daemonReads.socket.write(asks.slice(62));
  same("what NATS hears of it", await natsHeard(), `${acknowledged(2)}${asks}`);
  same("the next one", await tells(event(3, "backlog")), event(3, "backlog"));
  through.off("T-1", "lose");
  same("the lost message comes again", await tells(event(2, "backlog", 2)), nothing(2));
  same("and NATS hears it again", await natsHeard(), acknowledged(2, 2));
  const repeated = event(2, "backlog");
  same("the same message for a pod", await tells(repeated, podReads), repeated);
  same("what the daemon heard", met(), [
    { door: "nats", action: "count", requests: 1, most: 1, same: 0 },
  ]);
  await fault("nats hold", { times: "1", match: "^MSG notifications\\.dispatch\\." });
  const headed =
    "HMSG T-1.x 1 $JS.ACK.EVENTS.daemon.1.4.4.1.0 24 28\r\nNATS/1.0\r\nbacklog: 1\r\n\r\ntodo\r\n";
  same("a message with headers", await tells(headed), headed);
  const position = event(5, "backlog", 1, "T-1", "daemon-probe");
  same("a read of the daemon's position", await tells(position), position);
  const unasked = "MSG _INBOX.a.b 3 3\r\nT-1\r\n";
  same("an answer of NATS", await tells(unasked), unasked);
  same("a held message", await tells(event(5, "backlog")), nothing(5));
  same("the held message comes again", await tells(event(5, "backlog", 2)), nothing(5));
  const neighbours = event(5, "todo", 1, "T-1", "handoff");
  same("the same message for another reader", await tells(neighbours), neighbours);
  same("one after it", await tells(event(6, "todo")), event(6, "todo"));
  same("before the end", met()[0].requests, 1);
  through.off("T-1", "hold");
  same("after the end", await daemonReads.has("\r\n"), event(5, "backlog"));
  same("and counted", met()[0].requests, 2);
  same("what NATS hears of a held message", await natsHeard(), "");
  const halves = event(7, "backlog backlog");
  daemonReads.from.write(halves.slice(0, 70));
  await Bun.sleep(20);
  same("a message in two pieces", await tells(halves.slice(70)), halves);
  await fault("nats hold");
  const second = await reads("127.0.0.3");
  same("two messages held", await tells(event(9, "a") + event(10, "b")), nothing(9) + nothing(10));
  same("on a second connection", await tells(event(9, "a", 2), second), nothing(9));
  through.off("T-1", "hold");
  same("their order", await daemonReads.has(event(10, "b")), event(9, "a") + event(10, "b"));
  same("and the second connection", await tells("", second), "");
  second.socket.destroy();
  await fault("nats hold");
  same("a message held again", await tells(event(8, "x")), nothing(8));
  daemonReads.socket.destroy();
  await daemonReads.ended;
  const later = await reads("127.0.0.2");
  const lostAgain = await tells(event(2, "backlog", 3), later);
  same("the lost message on the next connection", lostAgain, nothing(2));
  same("the same on the next connection", await tells(event(8, "x", 2), later), nothing(8));
  through.off("T-1", "hold");
  same("where it goes on", await later.has("\r\n"), event(8, "x", 2));
  await fault("nats refuse", { instead: nobody });
  same("a refusal for nobody", await tells("", later), "");
  through.off("T-1", "refuse");
  await fault("nats refuse");
  await later.ended;
  same("the pod's connection to NATS", await tells("", podReads), "");
  const late = net.connect({ port: natsPort, host: "127.0.0.1", localAddress: "127.0.0.2" });
  const closed = Promise.withResolvers<string>();
  late.on("error", () => {}).on("close", () => closed.resolve("closed"));
  same("a new connection to NATS", await closed.promise, "closed");
  same("the cut and the refusal", met()[1].requests, 2);
  through.off("T-1", "refuse");
  const again = await reads("127.0.0.2");
  again.from.write("no NATS\r\n");
  await again.ended;
  podReads.socket.destroy();
  through.off("T-1");

  const slowly = slow.listen();
  for (const server of slowly) await listening(server);
  const [slowDispatch, slowStore] = slowly.map(portOf);
  podsRead = Promise.withResolvers<void>();
  const begins = slow.on(order("store refuse", { times: "2" }));
  const arrived = once(slowly[1], "connection");
  const crossing = connect("127.0.0.1", slowStore);
  await arrived;
  podsRead.resolve();
  await begins;
  same("a connection while the fault begins", await (await crossing).end, "");
  same("how often it is counted", slow.met("T-1")[0].requests, 1);
  slow.off("T-1");
  await slow.on(order("store count", { times: "1" }));
  await slow.on(order("dispatch count"));
  podsRead = Promise.withResolvers<void>();
  podsRead.reject(new Error("no pods"));
  const counted = await connect("127.0.0.1", slowStore);
  counted.socket.destroy();
  same("a connection that is counted, without the pods", await counted.end, "hello");
  same("a request that is counted", await send(slowDispatch, "/a", "b"), "200 POST /a b");
  podsRead = Promise.withResolvers<void>();
  podsRead.resolve();
  await slow.on(order("store refuse", { times: "1" }));
  podsRead = Promise.withResolvers<void>();
  podsRead.reject(new Error("no pods"));
  const cutConnection = await connect("127.0.0.1", slowStore);
  same("a connection that is refused, without the pods", await cutConnection.end, "");
  for (const server of [...servers, ...slowly, upstream, echo, nats]) server.close();

  same(
    "the doors",
    entrancesOf("dispatch=8781=http://d:8766  daemon=8784=http://l:1").map((one) => one.door),
    ["dispatch", "daemon"]
  );

  const copyFiles = mkdtempSync(join(tmpdir(), "agent-staging-"));
  const madeBy = join(copyFiles, "manifest.json");
  const printer = join(copyFiles, "dispatch");
  writeFileSync(
    madeBy,
    '{"issue":"T-1","target":{"mode":"scratch","dispatch":"http://127.0.0.1:1"}}'
  );
  writeFileSync(
    printer,
    '#!/bin/sh\nenv | grep -E "^(DISPATCH|AGENT_SECRETS)_" | sort | tr "\\n" " "\n',
    { mode: 0o755 }
  );
  const before = { ...process.env };
  for (const name of Object.keys(before))
    if (/^(DISPATCH|AGENT_SECRETS)_/.test(name)) delete process.env[name];
  const asTarget = async (target: string, settings: Record<string, string> = {}) => {
    Object.assign(process.env, settings, { STAGING_RUN_TARGET: target });
    const tries = [() => call(["read", "T-1", "nothing"]), () => dispatch("whoami")];
    return Promise.all(tries.map((go) => go().catch((error) => error.message)));
  };
  Object.assign(process.env, {
    AGENT_STAGING_CONTEXT: "staging",
    AGENT_STAGING_DISPATCH_HOST: "d",
    AGENT_STAGING_NAMESPACE: "n",
    DISPATCH_TOKEN: "own",
    DISPATCH_RESULTS_TOKEN: "own",
    AGENT_SECRETS_URL: "http://own",
    AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
    STAGING_RUN_MANIFEST: madeBy,
    STAGING_RUN_DISPATCH_BIN: printer,
    STAGING_RUN_DISPATCH_URL: "http://127.0.0.1:1/",
    STAGING_RUN_BROKER_URL: "http://b",
    STAGING_RUN_SCRATCH_TOKEN: "scratch",
  });
  same("a copy's run on another cluster", await asTarget("scratch"), [
    "AGENT_STAGING_CONTEXT is staging, want the kind cluster of this copy",
    "DISPATCH_HOST=omp DISPATCH_SESSION_ID=staging-run-probe DISPATCH_TOKEN=scratch DISPATCH_URL=http://127.0.0.1:1/ ",
  ]);
  const elsewhere = "STAGING_RUN_DISPATCH_URL is not the Dispatch of this copy";
  same(
    "a copy's run on another Dispatch",
    await asTarget("scratch", { STAGING_RUN_DISPATCH_URL: "http://d" }),
    [elsewhere, elsewhere]
  );
  same("a copy's issue on staging", await asTarget("staging"), [
    "T-1 is not the issue of this run on staging",
    "AGENT_SECRETS_MACHINE_IDENTITY=token-file AGENT_SECRETS_URL=http://b DISPATCH_RESULTS_TOKEN=own DISPATCH_URL=http://d ",
  ]);
  const neither = "STAGING_RUN_TARGET is single-node, want staging or scratch";
  same("a third kind of target", await asTarget("single-node"), [neither, neither]);
  for (const name of Object.keys(process.env)) if (!(name in before)) delete process.env[name];
  Object.assign(process.env, before);
  rmSync(copyFiles, { recursive: true });

  const daemonFiles = mkdtempSync(join(tmpdir(), "agent-staging-"));
  const config = join(daemonFiles, configKey);
  writeFileSync(config, "project: T\noperator_token_file: /run/token\n");
  writeFileSync(join(daemonFiles, "legion"), '#!/bin/sh\nprintf "%s\\n" "$@"\n', { mode: 0o755 });
  const words = ["project", "pause", "--reason", "two words"];
  const says = ["sh", "-c", `f=$1; shift; ${asOperator}`, "sh", config, ...words];
  same(
    "an order of the operator",
    (await run(says, { PATH: `${daemonFiles}:${process.env.PATH}` })).split("\n"),
    [...words, "--config", config, "--operator-token-file", "/run/token", ""]
  );
  rmSync(daemonFiles, { recursive: true });

  const home = (agent: string) => ({ XDG_STATE_HOME: `${stateDir}/${agent}` });
  const settings = { LEGION_ROLE: "implementer", LEGION_GENERATION: "3" };
  const claude = {
    ...home("task-1f"),
    ...settings,
    CLAUDE_CONFIG_DIR: `${stateDir}/task-1f/claude`,
  };
  const asleep = async (env: Record<string, string>) => {
    const process = Bun.spawn(["sleep", "900"], { env, detached: true });
    while (readFileSync(`/proc/${process.pid}/comm`, "utf8") !== "sleep\n") await Bun.sleep(10);
    return process;
  };
  const sleeping = await Promise.all([claude, home("architect"), {}].map(asleep));
  const listed = await run(["bun", "-e", listing])
    .then(processesIn)
    .finally(() => {
      for (const process of sleeping) process.kill();
    });
  same(
    "the processes of the agents",
    sleeping.map(({ pid }) => {
      const one = listed.find((each) => each.pid === pid);
      return one && [one.name, one.word, one.agent, one.role, one.generation, one.claude];
    }),
    [
      ["sleep", "900", "task-1f", "implementer", 3, true],
      ["sleep", "900", "architect", "", null, false],
      ["sleep", "900", "", "", null, false],
    ]
  );
  const [stays, leaves] = await Promise.all([asleep({}), asleep({})]);
  leaves.kill();
  await leaves.exited;
  const stopped = async (want: boolean) => {
    const is = () => / T /.test(readFileSync(`/proc/${stays.pid}/stat`, "utf8"));
    for (let tries = 0; is() !== want && tries < 100; tries++) await Bun.sleep(100);
    return is();
  };
  const stop = Bun.spawn(["sh", "-c", freeze(`${leaves.pid} ${stays.pid}`, 5)], {
    stderr: "ignore",
  });
  same("a stop that misses a process fails", (await stop.exited) !== 0, true);
  same("and stops the other", await stopped(true), true);
  same("which goes on by itself", await stopped(false), false);
  stays.kill("SIGKILL");

  const parent = Bun.spawn(["sh", "-c", "sleep 900 & sleep 900 & wait"], { detached: true });
  const beside = await asleep({});
  const family = async () => {
    const listed = processesIn(await run(["bun", "-e", listing]));
    return listed.filter((each) => [each.pid, each.parent].includes(parent.pid));
  };
  while ((await family()).filter(({ name }) => name === "sleep").length < 2) await Bun.sleep(10);
  const states = async () =>
    [...(await family()).map(({ pid }) => pid), beside.pid].map(
      (pid) => readFileSync(`/proc/${pid}/stat`, "utf8").split(") ")[1][0] === "T"
    );
  const pause = async (top: number) => JSON.parse(await run(["bun", "-e", pausing(top)]));
  same("a pause", await pause(parent.pid), { stopped: 3, left: [] });
  same("who is paused", await states(), [true, true, true, false]);
  for (const { pid } of await family()) process.kill(pid, "SIGKILL");
  await parent.exited;
  beside.kill();
  same("a pause of nobody", await pause(parent.pid), { stopped: 0, left: [] });
  same("a whole pause", pausedOf({ stopped: 3, left: [] }), 3);
  for (const half of [
    { stopped: 0, left: [] },
    { stopped: 2, left: [{ pid: 1, name: "legion" }] },
  ])
    try {
      pausedOf(half);
      same("a pause in part", "taken", "refused");
    } catch {}

  const item = (more: Partial<PodItem>): PodItem => ({
    metadata: { name: "p", uid: "u" },
    spec: {
      nodeName: "n",
      containers: [
        { name: "other", readinessProbe: { periodSeconds: 1, failureThreshold: 1 } },
        { name: "roles", readinessProbe: { periodSeconds: 10, failureThreshold: 30 } },
      ],
    },
    status: {
      phase: "Running",
      containerStatuses: [{ name: "roles", ready: true, restartCount: 1 }],
      conditions: [
        { type: "ContainersReady", status: "True", lastTransitionTime: "1970-01-01T00:01:00Z" },
      ],
    },
    ...more,
  });
  const well = { name: "p", uid: "u", node: "n", phase: "Running", ready: true, restarts: 1 };
  const probe = { period: 10, failures: 30 };
  same("a pod that answers", lookAt(item({})), { ...well, probe, unready: null, ending: null });
  same(
    "a pod that the daemon ends",
    lookAt(
      item({
        metadata: {
          name: "p",
          uid: "u",
          deletionTimestamp: "1970-01-01T00:02:10Z",
          deletionGracePeriodSeconds: 30,
        },
        status: {
          phase: "Running",
          containerStatuses: [{ name: "roles", ready: false, restartCount: 1 }],
          conditions: [
            { type: "Ready", status: "False", lastTransitionTime: "1970-01-01T00:00:01Z" },
            {
              type: "ContainersReady",
              status: "False",
              lastTransitionTime: "1970-01-01T00:01:30Z",
            },
          ],
        },
      })
    ),
    { ...well, ready: false, probe, unready: 90, ending: 100 }
  );
  same("a pod without a probe", lookAt(item({ spec: {} })).probe, null);

  const agent = {
    token: "x-t-1-implementer",
    role: "implementer",
    generation: 2,
    state: "running",
  };
  same(
    "the claims",
    [
      {
        ...agent,
        inTurn: true,
        session: "s",
        lastDeathCause: "no answer",
        locator: { sandbox: { podUid: "u" } },
      },
      { ...agent, inTurn: false, session: "", lastStartFailure: "no pod" },
    ].map(claimSaid),
    [
      {
        agent: agent.token,
        role: "implementer",
        state: "running",
        generation: 2,
        pod: "u",
        died: "no answer",
        failed: null,
      },
      {
        agent: agent.token,
        role: "implementer",
        state: "running",
        generation: 2,
        pod: null,
        died: null,
        failed: "no pod",
      },
    ]
  );
  const tree = (
    pid: number,
    parent: number,
    name: string,
    more: Partial<Process> = {}
  ): Process => ({
    pid,
    parent,
    name,
    word: "",
    role: "implementer",
    generation: 3,
    agent: "task-1f",
    claude: true,
    codex: false,
    hidden: false,
    ...more,
  });
  const pidsOf = (...processes: Process[]) => programsIn(processes).map((each) => each.pids);
  const plain = { claude: false };
  const underLegion = [
    tree(8, 1, "legion", plain),
    tree(9, 8, "omp", plain),
    tree(10, 9, "omp", plain),
    tree(11, 1, "omp daemon brok", plain),
    tree(4, 8, "bash", plain),
    tree(7, 4, "omp", plain),
    tree(12, 8, "omp", plain),
  ];
  same(
    "the program without what it started",
    [
      pidsOf(tree(5, 1, "bun"), tree(6, 5, "claude"), tree(7, 6, "bash"), tree(8, 7, "claude")),
      pidsOf(tree(6, 1, "claude"), tree(7, 6, "sleep"), tree(8, 1, "envoy-agent")),
      pidsOf(...underLegion),
      programsIn(underLegion)[0].program,
      programsIn([tree(6, 1, "claude")])[0].program,
    ],
    [[[5, 6]], [[6]], [[8, 9]], "omp", "claude-code"]
  );

  const launched = (...launches: Workflow["attempts"][number]["launches"]): Workflow => ({
    attempts: [{ definition: { role: "implementer" }, launches }],
  });
  same(
    "the session of an agent",
    [
      launched(
        { agent_key: "a", session: "s1", ended_at: null },
        { agent_key: "b", session: "s2" }
      ),
      launched({ agent_key: "a", session: "s1" }, { agent_key: "a", session: "s2", ended_at: "x" }),
      launched({ agent_key: "a", session: "s1", ended_at: "x" }, { agent_key: "a" }),
      launched({ agent_key: "a" }),
    ].map((work) => sessionOf(work, "a")),
    ["s1", "s1", "s1", null]
  );
  same(
    "the settings without what opens something",
    withoutSecrets({
      acp_roles: ["tester"],
      postgres_dsn: "postgres://a:b@c",
      nats_urls: ["nats://a:b@c"],
      stores: [{ url: "http://a:b@c", limit: 3 }],
    }),
    { acp_roles: ["tester"], stores: [{ limit: 3 }] }
  );

  const saved = (kind: string, key: string, launch: number, second: string, body: unknown) =>
    JSON.stringify({
      kind,
      key,
      attempt: "a",
      launch,
      saved_at: `2027-01-01T00:00:${second}Z`,
      body,
    });
  const facts = {
    commit: "c1",
    summary: "one\r\ntwo",
    pull_request: { repository: "o/r", number: 3 },
  };
  same(
    "what is saved",
    savedIn([
      ["./task-1f/agent/saved/k.json", saved("report", "k", 1, "01.5", facts)],
      ["./task-1f/agent/saved/k.answer.json", '{"status":201,"body":"{}"}'],
      ["./task-1f/agent/saved/l.json", saved("report", "l", 2, "01.4", JSON.stringify(facts))],
      ["./task-1f/agent/saved/w.json", saved("wait", "w", 2, "01.6", { until: "x" })],
    ]),
    {
      reports: [
        {
          key: "l",
          attempt: "a",
          launch: 2,
          saved_at: "2027-01-01T00:00:01.4Z",
          facts: ["one\ntwo", "", "c1", 3],
          answer: null,
        },
        {
          key: "k",
          attempt: "a",
          launch: 1,
          saved_at: "2027-01-01T00:00:01.5Z",
          facts: ["one\ntwo", "", "c1", 3],
          answer: "{}",
        },
      ],
      waits: [
        {
          key: "w",
          attempt: "a",
          launch: 2,
          saved_at: "2027-01-01T00:00:01.6Z",
          answer: null,
          wait: { until: "x" },
        },
      ],
    }
  );

  const checkout = mkdtempSync(join(tmpdir(), "agent-staging-commit-"));
  try {
    const git = (...args: string[]) => run(["git", "-C", join(checkout, "one/two"), ...args]);
    mkdirSync(join(checkout, "one/two"), { recursive: true });
    await git("init", "-q");
    await git(
      ...["-c", "user.name=x", "-c", "user.email=x@example.com"],
      ...["commit", "-q", "--allow-empty", "-m", "x"]
    );
    const sha = (await git("rev-parse", "HEAD")).trim();
    const search = (...of: [string, string[]]) =>
      run(["sh", "-c", searchOf(...of)]).then(
        (said) => said.trim(),
        () => "not read"
      );
    same("a commit on the disk", await search(sha, [checkout]), "held");
    same("a commit that is gone", await search("0".repeat(40), [checkout]), "absent");
    same(
      "a disk without a repository",
      await search(sha, [join(checkout, "one/none")]),
      "not read"
    );
    const object = join(checkout, "one/two/.git/objects", sha.slice(0, 2), sha.slice(2));
    rmSync(object);
    writeFileSync(object, "no object");
    same("a commit that nobody can read", await search(sha, [checkout]), "not read");
  } finally {
    rmSync(checkout, { recursive: true, force: true });
  }
  same(
    "what has no answer",
    unansweredIn([
      ["./task-1f/agent/saved/k.json", saved("report", "k", 1, "01.5", facts)],
      ["./task-1f/agent/saved/k.answer.json", '{"status":201,"body":"{}"}'],
      ["./task-1f/agent/saved/l.json", saved("report", "l", 2, "01.4", facts)],
      ["./task-1f/agent/saved/w.json", saved("wait", "w", 2, "01.6", { until: "x" })],
      ["./task-1f/agent/saved/task.json", '{"state":"started"}'],
    ]),
    ["./task-1f/agent/saved/l.json"]
  );

  const row = (type: string, uuid: string, content: unknown, more = {}) =>
    JSON.stringify({
      type,
      uuid,
      timestamp: "1970-01-01T00:00:09.500Z",
      message: { content },
      ...more,
    });
  const files: [string, string][] = [
    [
      "./task-1f/claude/projects/p/1.jsonl",
      [
        row("user", "1", "do it"),
        row("user", "1", "do it"),
        row("user", "2", "aside", { isSidechain: true }),
        row("assistant", "3", [
          { type: "text", text: "I do." },
          { type: "tool_use", id: "t", name: "Bash", input: { command: "ls" } },
        ]),
        row("user", "4", [{ type: "tool_result", tool_use_id: "t", content: [{ text: "a" }] }]),
        JSON.stringify({
          type: "attachment",
          uuid: "5",
          attachment: { prompt: [{ text: "more" }] },
        }),
        '{"type":"us',
      ].join("\n"),
    ],
  ];
  const omp = (id: string, message: unknown, more = {}) =>
    JSON.stringify({
      type: "message",
      id,
      timestamp: "1970-01-01T00:00:09.500Z",
      message,
      ...more,
    });
  const bash = { type: "toolCall", id: "c1", name: "bash", arguments: { command: "ls" } };
  const calls = {
    role: "assistant",
    content: [{ type: "thinking" }, { type: "text", text: "I look" }, bash],
  };
  const only = { role: "assistant", content: [{ ...bash, id: "c2" }] };
  const cut = (id: string) => [
    { type: "text", text: "half" },
    { ...bash, id },
  ];
  const skill =
    '{"type":"custom_message","id":"7b","customType":"skill-prompt","attribution":"user","content":"a skill"}';
  const kept = [
    '{"type":"session","id":"s"}',
    omp("1", { role: "user", attribution: "user", content: [{ type: "text", text: "a task" }] }),
    omp("2", calls),
    omp("3", {
      role: "toolResult",
      ...{ toolCallId: "c1", toolName: "bash" },
      content: [
        { type: "text", text: "one" },
        { type: "image", data: "x" },
        { type: "text", text: "two" },
      ],
    }),
    omp("2-copy", calls, { copyOf: "2" }),
    omp("4-copy", only, { copyOf: "4" }),
    omp("4-again", only, { copyOf: "4" }),
    omp("5", { role: "user", attribution: "agent", content: "a job ended" }),
    omp("6", { role: "developer", content: [{ type: "text", text: "a rule" }] }),
    '{"type":"custom_message","id":"7","customType":"envoy","content":"a notice"}',
    skill,
    omp("8", {
      ...{ role: "assistant", content: cut("c3"), stopReason: "error" },
      ...{ errorStatus: 529, errorMessage: "busy" },
    }),
    omp("8b", { role: "toolResult", toolCallId: "c3", toolName: "bash", content: "not run" }),
    omp("8c", { role: "assistant", content: cut("c4"), stopReason: "aborted" }),
    omp("8d", { role: "assistant", content: "I go on", stopReason: "stop" }),
    '{"type":"compaction","id":"9","content":"x"}',
    '{"type":"message","id":"10',
  ].join("\n");
  const line = (id: string, kind: string, name: string, text: string, at: number | null = 9.5) => ({
    ...{ at, id, kind, name, text },
  });
  const at = (second: number, id: string) =>
    omp(id, { role: "user", content: `${second}` }).replace("09.500", `0${second}.000`);
  const two = [
    [at(1, "a"), at(4, "b")],
    [at(2, "a"), skill, at(3, "b")],
  ].map((of) => of.join("\n"));
  same(
    "two sessions of one agent",
    inOrder(two.map(storedIn)).map(({ text }) => text),
    ["1", "2", "a skill", "3", "4"]
  );
  same("a conversation of Oh My Pi", storedIn(kept), [
    line("1", "message", "", "a task"),
    line("2", "answer", "", "I look"),
    line("c1", "call", "bash", '{"command":"ls"}'),
    line("c1", "result", "bash", "one\ntwo"),
    line("c2", "call", "bash", '{"command":"ls"}'),
    line("5", "message", "agent", "a job ended"),
    line("6", "message", "developer", "a rule"),
    line("7", "message", "envoy", "a notice", null),
    line("7b", "message", "", "a skill", null),
    line("8", "answer", "", "API Error: 529 busy"),
    line("8d", "answer", "", "I go on"),
  ]);
  same(
    "the sessions of the agents",
    sessionsOf(
      {
        attempts: [
          {
            definition: { role: "implementer" },
            launches: [
              { agent_key: "a", session: "s1" },
              { agent_key: "a", session: "s1" },
              { agent_key: "a" },
            ],
          },
          { definition: { role: "tester" }, launches: [{ agent_key: "b", session: "s2" }] },
          { definition: { role: "implementer" }, launches: [{ agent_key: "c", session: "s3" }] },
        ],
      },
      ["a", "c"]
    ),
    { all: ["s1", "s3"], runs: true }
  );
  const ended = launched({ agent_key: "a", session: "s1", ended_at: "x" }, { agent_key: "a" });
  same("no agent of a task runs", sessionsOf(ended, ["a"]), { all: ["s1"], runs: false });
  const claimOf = (slot: string, role: string, session?: string) =>
    ({ token: `legion-p-x-1-${slot}`, role, session }) as Claim;
  same(
    "the sessions of the claims",
    claimedBy(
      [
        claimOf("architect", "architect", "s4"),
        claimOf("task-1f", "implementer", "s5"),
        claimOf("task-2f", "implementer"),
      ],
      "X-1",
      "task-1f"
    ),
    ["s5"]
  );

<<<<<<< a41fe74f0507f8e1e2c7833fd7ecb3edd13d9178
  const namesIn = (work: Workflow, slots: string[], ...claims: Claim[]) => [
    ...namedBy(slots, work, claims, "X-1").values(),
  ];
  const agentOne = { agent_key: "one", session: "s1" };
  const inPlace1 = claimOf("place-1", "implementer", "s1");
  same(
    "the names of the agents in the places of a pod",
    [
      namesIn(launched(agentOne), ["place-1"], inPlace1),
      namesIn(
        launched({ ...agentOne, ended_at: "x" }, { ...agentOne, session: "s2" }),
        ["place-1", "place-2"],
        inPlace1,
        claimOf("place-2", "implementer", "s2")
      ),
      namesIn(launched(agentOne), ["place-1"], claimOf("place-1", "implementer", "s3")),
      namesIn(launched(agentOne), ["place-1"], claimOf("place-1", "implementer")),
      namesIn(launched(agentOne), ["one", "architect", "task-1f"]),
    ],
    [["one"], ["place-1", "one"], ["place-1"], ["place-1"], ["one", "architect", "task-1f"]]
  );
  const volume = mkdtempSync(join(tmpdir(), "agent-staging-"));
  for (const path of ["place-1/s1", "place-1/s9", "place-2/s2", "one/s0", "two/s1"]) {
    const [slot, session] = path.split("/");
    const folder = join(volume, slot, "claude/projects/-work");
    mkdirSync(folder, { recursive: true });
    writeFileSync(join(folder, `${session}.jsonl`), "");
  }
  const talks = await run(["sh", "-c", `cd '${volume}' && ${talksOf(["one"], ["s1", "s2"])}`]);
  same(
    "the files with the conversation of an agent",
    talks.trimEnd().split("\n").sort(),
    ["one/s0", "place-1/s1", "place-2/s2"].map((path) =>
      `./${path}.jsonl`.replace("/s", "/claude/projects/-work/s")
    )
  );
  rmSync(volume, { recursive: true });

=======
>>>>>>> e36598895be5
  const codexRows = [
    { type: "session_meta", payload: { id: "th" } },
    {
      type: "response_item",
      payload: { type: "message", role: "developer", content: [{ text: "rules" }] },
    },
    {
      type: "response_item",
      payload: { type: "message", role: "user", content: [{ text: "do it" }] },
    },
    { type: "event_msg", payload: { type: "user_message", message: "do it" } },
    { type: "response_item", payload: { type: "reasoning", summary: [] } },
    {
      type: "response_item",
      payload: {
        type: "function_call",
        name: "exec_command",
        call_id: "c1",
        arguments: '{"cmd":"sleep 100"}',
      },
    },
    {
      type: "response_item",
      payload: { type: "function_call_output", call_id: "c1", output: "slept" },
    },
    {
      type: "response_item",
      payload: {
        type: "local_shell_call",
        call_id: "c2",
        action: { command: ["bash", "-lc", "ls"] },
      },
    },
    {
      type: "response_item",
      payload: { type: "function_call_output", call_id: "c2", output: [{ text: "a" }] },
    },
    {
      type: "response_item",
      payload: { type: "message", role: "assistant", content: [{ text: "done" }] },
    },
    { type: "event_msg", payload: { type: "error", message: "429 quota" } },
    { type: "compacted", payload: { message: "summary" } },
  ].map((row) => JSON.stringify({ timestamp: "1970-01-01T00:00:09.500Z", ...row }));
  same("a conversation of Codex", rolloutIn([...codexRows, "{"].join("\n")), [
    { at: 9.5, id: "row-1", kind: "message", name: "developer", text: "rules" },
    { at: 9.5, id: "row-2", kind: "message", name: "", text: "do it" },
    {
      at: 9.5,
      id: "c1",
      kind: "call",
      name: "exec_command",
      text: '{"cmd":"sleep 100","command":"sleep 100"}',
    },
    { at: 9.5, id: "c1", kind: "result", name: "exec_command", text: "slept" },
    { at: 9.5, id: "c2", kind: "call", name: "local_shell", text: '{"command":"ls"}' },
    { at: 9.5, id: "c2", kind: "result", name: "local_shell", text: "a" },
    { at: 9.5, id: "row-9", kind: "answer", name: "", text: "done" },
    { at: 9.5, id: "row-10", kind: "answer", name: "", text: "API Error: 429 quota" },
  ]);
<<<<<<< a41fe74f0507f8e1e2c7833fd7ecb3edd13d9178
=======
  const script = [
    '// @exec: {"yield_time_ms":600000}',
    'let r = await tools.exec_command({"cmd":"dispatch task start \\"X\\"","yield_time_ms":30000});',
    'text(await tools.exec_command({cmd:"git push"}));',
  ].join("\n");
  const exec = { type: "custom_tool_call", name: "exec", call_id: "e1", input: script };
  same(
    "the commands in a script of Codex",
    JSON.parse(rolloutIn(JSON.stringify({ type: "response_item", payload: exec }))[0].text).command,
    'dispatch task start "X"\ngit push'
  );
>>>>>>> e36598895be5
  same("a conversation", conversationIn(files), [
    { at: 9.5, id: "1", kind: "message", name: "", text: "do it" },
    { at: 9.5, id: "3", kind: "answer", name: "", text: "I do." },
    { at: 9.5, id: "t", kind: "call", name: "Bash", text: '{"command":"ls"}' },
    { at: 9.5, id: "t", kind: "result", name: "Bash", text: "a" },
    { at: null, id: "5", kind: "message", name: "", text: "more" },
  ]);
  same(
    "the agents of a role",
    agentsIn(
      {
        attempts: [
          { definition: { role: "implementer" }, launches: [{ agent_key: "task-1f" }, {}] },
          { definition: { role: "tester" }, launches: [{ agent_key: "task-2f" }] },
        ],
      },
      "implementer"
    ),
    ["implementer", "task-1f"]
  );
  const deployment = (replicas: number, updatedReplicas: number, observedGeneration: number) =>
    serves({
      metadata: { generation: 4 },
      spec: { replicas: 1, selector: { matchLabels: {} } },
      status: { replicas, updatedReplicas, availableReplicas: 1, observedGeneration },
    });
  same(
    "a daemon that serves",
    [deployment(1, 1, 4), deployment(2, 1, 4), deployment(1, 0, 4), deployment(1, 1, 3)],
    [true, false, false, false]
  );

  const refused = (what: string, act: () => unknown) => {
    let got = "taken";
    try {
      act();
    } catch {
      got = "refused";
    }
    same(what, got, "refused");
  };
  const shim = { word: "worker-shim" };
  const relay = { word: `/opt/x${adapter}` };
  const other = { agent: "architect", role: "architect", claude: false };
  const older = [tree(5, 1, "legion", shim), tree(6, 5, "sh"), tree(7, 6, "claude")];
  const newer = [tree(8, 1, "legion"), tree(9, 8, "node", relay), tree(10, 9, "claude")];
  const codexAdapterWord = `/opt/legion/codex-acp/node_modules/@agentclientprotocol${codexAdapter}`;
  const ofCodex = { claude: false, codex: true };
  const codexStarted = [
    tree(20, 1, "legion", { claude: false }),
    tree(21, 20, "node", { ...ofCodex, word: codexAdapterWord }),
    tree(22, 21, "codex", ofCodex),
    tree(23, 22, "bash", ofCodex),
  ];
  same(
    "an agent of Codex in the launcher",
    startedIn(codexStarted).map(({ agent, way, claude, codex, pids }) => [
      agent,
      way,
      claude,
      codex,
      pids,
    ]),
    [["task-1f", "v2", false, true, [21, 22]]]
  );
  same(
    "the program of an agent of Codex",
    programsIn(codexStarted.slice(1)).map(({ program }) => program),
    ["codex"]
  );
  same(
    "how each agent was started",
    startedIn([
      ...older,
      tree(11, 7, "claude"),
      ...newer,
      tree(12, 1, "legion", { ...shim, ...other }),
      tree(13, 12, "omp", other),
      tree(14, 1, "legion", { ...shim, agent: "tester" }),
    ]).map(({ agent, way, claude, pids }) => [agent, way, claude, pids]),
    [
      ["task-1f", "v1", true, [7]],
      ["task-1f", "v2", true, [9, 10]],
      ["architect", "v1", false, [13]],
    ]
  );

  const claim = (token: string, role: string, more: Partial<Claim> = {}): Claim => ({
    token,
    role,
    generation: 3,
    state: "running",
    inTurn: true,
    session: "s",
    locator: { sandbox: { podUid: "u" } },
    ...more,
  });
  const claims = [
    claim("legion-t-t-1-task-1f", "implementer"),
    claim("legion-t-controller", "controller", { locator: { sandbox: { podUid: "v" } } }),
  ];
  same(
    "the starts in a pod",
    startsIn("u", "T-1", claims, startedIn(older)).map(({ start }) => start),
    [
      {
        agent: "legion-t-t-1-task-1f",
        role: "implementer",
        generation: 3,
        way: "v1",
        turn: true,
      },
    ]
  );
  refused("a claim that runs without its program", () => startsIn("u", "T-1", claims, []));
  refused("a program that the daemon does not have", () =>
    startsIn("u", "T-1", [], startedIn(older))
  );
  refused("a program of another start", () =>
    startsIn("u", "T-1", [{ ...claims[0], generation: 4 }], startedIn(older))
  );
  const queued = { ...claims[0], state: "queued" };
  same("a claim without a program yet", startsIn("u", "T-1", [queued], []), []);

  const scratch = mkdtempSync(join(tmpdir(), "agent-staging-"));
  const talkFile = join(scratch, "s.jsonl");
  const entries = [
    '{"type":"session","id":"s"}',
    '{"uuid":"1"}',
    '{"uuid":"1"}',
    '{"id":"2"}',
    "{",
  ];
  writeFileSync(talkFile, entries.join("\n"));
  const wanted = [`${scratch.slice(1)}/*.jsonl`, ""].map((glob) => ({ glob, file: "" }));
  same(
    "the first entry and the number of entries",
    JSON.parse(await run(["bun", "-e", `await (${readTalks})(${JSON.stringify(wanted)})`])),
    [{ first: "1", entries: 2 }, null]
  );

  const storeDir = join(scratch, "task-1f/dispatch/sessions/s");
  mkdirSync(storeDir, { recursive: true });
  const store = new Database(join(storeDir, "legion-task-reports.sqlite"));
  for (const [n, table] of ["pending_reports", "settled_reports", "refused_reports"].entries()) {
    store.run(`create table ${table} (identity text)`);
    store.run(`insert into ${table} values (?)`, [JSON.stringify(["s", "i", "RUN", n + 1, "b"])]);
  }
  store.close();
  const stored = await run(["bun", "-e", `(${readOlderReports})(${JSON.stringify(scratch)})`]);
  rmSync(scratch, { recursive: true });
  same(
    "the reports of the older way",
    olderReports(stored).toSorted((one, next) => one.launch - next.launch),
    [
      { attempt: "run", launch: 1, answer: null },
      { attempt: "run", launch: 2, answer: "settled" },
      { attempt: "run", launch: 3, answer: "refused" },
    ]
  );

  const disk: [string, string][] = [
    ["./task-1f/claude/projects/p/1.jsonl", '{"a":1}\n'],
    ["./task-1f/claude/envoy-host-records-s.ndjson", '{"b":2}'],
    ["./task-1f/agent/journal/state.json", '{"v":1}'],
  ];
  same("the records of an agent", recordsIn(disk), {
    older: '{"a":1}\n{"b":2}\n',
    launcher: '{"v":1}\n',
  });
  for (const [path] of disk)
    refused(`the records without ${path}`, () => recordsIn(disk.filter(([one]) => one !== path)));

  const boot = { msg: "legion workflow boot stage", stage: "config" };
  const booted = { msg: "legion daemon started" };
  const moved = { msg: `${rolesLine}, which read`, roles: ["implementer"] };
  same(
    "the roles that the daemon read",
    [[boot, moved, booted], [boot, booted], [boot, moved], [moved, booted], []].map(rolesRead),
    [["implementer"], [], null, null, null]
  );

  const programs = "worker_backends:\n  implementer: claude\n  architect: codex\n  planner: omp\n";
  const given = `a: 1\nacp_roles: [implementer]\n${programs}`;
  const taken = withRoles(given, []);
  same("a line that is changed", taken, `a: 1\nacp_roles: []\n${programs}`);
  same("and put back", withRoles(taken, ["implementer"]), given);
  const own = withRoles(programs, ["implementer"]);
  same("a line that is added", own, `${programs}acp_roles: [implementer]${ownLine}\n`);
  same("and taken out", withRoles(own, []), programs);
  same("no line and no roles", withRoles(programs, []), programs);
  refused("a role on Codex", () => withRoles(given, ["architect"]));
  const asked = ["architect", "implementer", "planner", "tester"];
  same("the roles that cannot move", immovable(given, asked), ["architect"]);
  same("no program is named", immovable("a: 1\n", asked), []);
  const commented = given.replace("]", "] # by hand");
  same("a comment is lost", withRoles(withRoles(commented, []), ["implementer"]), given);
  refused("a list on more lines", () => withRoles(`acp_roles:\n  - implementer\n${programs}`, []));

  const field = (manager: string, operation: string, key = configKey) => ({
    manager,
    operation,
    fieldsV1: { "f:data": { [`f:${key}`]: {} } },
  });
  const map = (...managedFields: ReturnType<typeof field>[]): ConfigMap => ({
    metadata: { name: "c", managedFields },
    data: { [configKey]: given, other: "x" },
  });
  const owners = [field("x", "Update"), field("y", "Apply", "other"), field("z", "Apply")];
  same("the write of the owner", changed(map(...owners), []), {
    manager: "z",
    map: { metadata: { name: "c" }, data: { [configKey]: taken, other: "x" } },
  });
  refused("a setting without an owner", () => changed(map(owners[0]), []));
  refused("a setting with two", () => changed(map(...owners, field("w", "Apply")), []));
  if (faults > 0) process.exit(1);
  console.log("ok self-test");
  process.exit(0);
}

const argv = process.argv.slice(2);
try {
  if (argv[0] === "serve") await serve();
  else if (argv[0] === "--self-test") await selfTest();
  else {
    const answer = await call(argv);
    if (answer !== undefined) console.log(JSON.stringify(answer));
  }
} catch (error) {
  console.error(`agent-staging: ${error instanceof Error ? error.message : String(error)}`);
  process.exit(error instanceof NothingEnded ? 3 : 2);
}
