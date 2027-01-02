#!/usr/bin/env bun
import { Database } from "bun:sqlite";
import { generateKeyPairSync } from "node:crypto";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import * as http from "node:http";
import * as net from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseArgs } from "node:util";

const usage = `agent-staging.ts: faults in the network of a staging deployment of Legion, and readings of its agents

  agent-staging.ts serve
      the pass-through: a pod in front of the services that AGENT_STAGING_DOORS names
  agent-staging.ts check-executor-registration
      check the harness database's Stop registration schema and read permissions
  agent-staging.ts on ISSUE DOOR ACTION [--from pod|daemon] [--match 'METHOD PATH-REGEX']
                   [--body REGEX] [--times N] [--instead NOBODY-1]
  agent-staging.ts off ISSUE [DOOR]
  agent-staging.ts met ISSUE
  agent-staging.ts do ISSUE kill agent|envoy-agent|launcher [ROLE]
  agent-staging.ts do ISSUE end-pod|lose-pod|lose-saved
  agent-staging.ts do ISSUE pause-pod
  agent-staging.ts do ISSUE copy-saved agent|daemon
  agent-staging.ts do ISSUE say TEXT [ROLE]
  agent-staging.ts do ISSUE daemon stop|start|restart|pause|resume
  agent-staging.ts do ISSUE restart CLAIM N
  agent-staging.ts read ISSUE work|pod|agents|conversation|saved|sent|published|log|setting [ROLE]
  agent-staging.ts read ISSUE child ROLE SESSION
  agent-staging.ts read ISSUE starts|reports|daemon
  agent-staging.ts read ISSUE executor ROLE
  agent-staging.ts read ISSUE daemon-pods|pods|claims
  agent-staging.ts read ISSUE records CLAIM
  agent-staging.ts read ISSUE commit SHA
  agent-staging.ts read ISSUE enrollment-before CLAIM
  agent-staging.ts read ISSUE enrollment CLAIM HARNESS_POD --baseline FILE
  agent-staging.ts project roles [set [ROLE...] [--lose ISSUE]|immovable ROLE...]
  agent-staging.ts project backend [ROLE PROGRAM]
  agent-staging.ts --self-test

scripts/e2e/docs/agent-staging.md says what each word does and what it prints.`;

const passThrough = "app=agent-staging";
const switchPort = 8780;
const largestBody = 32 << 20;
const longestFault = 3 * 60 * 60 * 1000;
const mostKept = 20_000;
const nobody = "NOBODY-1";
const stateDir = "/legion/scratch/state";
const repositories = ["/legion/repos", "/legion/workspaces"];
const configDir = "/etc/legion-config";
const configKey = "legion.yaml";
const turnWait = 60_000;
const savedRoute =
  /^\/api\/v2\/issues\/([^/?]+)\/(?:runs\/([^/?]+)\/reports|workflow\/waits\/[^/?]+)(?:\?|$)/;
const brokerKeys = "/var/run/legion/roles/.broker-keys";
const findSaved = "find . -path '*/saved/*.json' -type f";

const doors = ["dispatch", "envoy", "model", "daemon", "store"] as const;
type Door = (typeof doors)[number];
const streams: Door[] = ["daemon", "store"];
const actions = ["count", "delay", "lose-answer", "status", "hold", "late", "refuse"] as const;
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
  times: number;
};
type Fault = Order & {
  until: number;
  requests: number;
  most: number;
  firstAt?: number;
  toolCall?: string;
  keys: Map<string, number>;
  waiting: Set<() => void>;
};
type Seen = { door: Door; method: string; path: string; body: string; pod?: string };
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
  if (fault.door !== seen.door) return false;
  const own = seen.pod === fault.issue;
  const daemon =
    !own &&
    (["dispatch", "envoy"].includes(seen.door) ||
      (seen.door === "model" && !seen.pod && fault.from === "daemon"));
  const named = daemon && names(fault.issue, `${decoded(seen.path)}\n${seen.body}`);
  if (fault.from === "pod" ? !own : fault.from === "daemon" ? !named : !own && !named) return false;
  if (fault.match && !new RegExp(fault.match).test(`${seen.method} ${decoded(seen.path)}`))
    return false;
  return !fault.body || new RegExp(fault.body).test(seen.body);
}

function requestToolCall(body: string, match: string): string | undefined {
  type Item = {
    type?: string;
    role?: string;
    tool_use_id?: string;
    tool_call_id?: string;
    call_id?: string;
    content?: unknown;
    output?: unknown;
  };
  let request: { messages?: Item[]; input?: Item[] };
  try {
    request = JSON.parse(body);
  } catch {
    return undefined;
  }
  const messages = Array.isArray(request?.messages) ? request.messages : [];
  const items = [
    ...(Array.isArray(request?.input) ? request.input : []),
    ...messages.flatMap((message) => [
      message,
      ...(Array.isArray(message?.content) ? message.content : []),
    ]),
  ];
  const pattern = new RegExp(match);
  const calls = new Set(
    items.flatMap((item) => {
      if (!item || !pattern.test(JSON.stringify(item.output ?? item.content ?? ""))) return [];
      if (item.type === "tool_result") return item.tool_use_id ?? [];
      if (item.type === "function_call_output") return item.call_id ?? [];
      if (item.role === "tool") return item.tool_call_id ?? [];
      return [];
    })
  );
  return calls.size === 1 ? [...calls][0] : undefined;
}

function note(fault: Fault, seen: Seen, key: string | undefined) {
  fault.requests++;
  if (fault.door === "model" && fault.from === "daemon" && fault.requests === 1) {
    fault.firstAt = Date.now() / 1000;
    if (fault.body) fault.toolCall = requestToolCall(seen.body, fault.body);
  }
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

class PassThrough {
  readonly faults: Fault[] = [];
  readonly published: Published[] = [];
  readonly sent: Sent[] = [];
  readonly forgotten = new Set<unknown[]>();
  private pods = new Map<string, Sender>();
  private readonly lastPods = new Map<string, Sender>();
  private reading: Promise<void> | undefined;
  private readonly open = new Map<net.Socket, { door: Door; address: string }>();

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
    if (!streams.includes(fault.door) || fault.action !== "refuse") return;
    for (const [socket, { door, address }] of this.open)
      if (
        !(socket.destroyed || spent(fault)) &&
        door === fault.door &&
        this.pods.get(address)?.issue === fault.issue
      ) {
        fault.requests++;
        socket.destroy();
      }
  }

  private end(ends: (fault: Fault) => boolean) {
    for (const fault of this.faults.filter(ends)) {
      this.faults.splice(this.faults.indexOf(fault), 1);
      for (const go of fault.waiting) go();
    }
  }

  off(owner: string, door?: string) {
    this.end((fault) => fault.owner === owner && (!door || fault.door === door));
  }

  met(owner: string) {
    return this.faults
      .filter((fault) => fault.owner === owner)
      .map(({ door, action, requests, most, keys, firstAt, toolCall }) => ({
        door,
        action,
        requests,
        most,
        same: Math.max(0, ...keys.values()),
        ...(firstAt === undefined ? {} : { firstAt, toolCall }),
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
      streams.includes(entrance.door) ? this.streamDoor(entrance) : this.requestDoor(entrance)
    );
  }

  private streamDoor({ door, listen, upstream }: Entrance): net.Server {
    const server = net.createServer({ allowHalfOpen: true }, async (socket) => {
      socket.on("error", () => socket.destroy());
      const address = (socket.remoteAddress ?? "").replace(/^::ffff:/, "");
      this.open.set(socket, { door, address });
      socket.on("close", () => this.open.delete(socket));
      if (this.faults.some((fault) => fault.door === door)) {
        try {
          const pod = await this.podAt(door, address);
          if (socket.destroyed) return;
          const fault = this.meet({ door, method: "", path: "", body: "", pod });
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
      socket.pipe(onward);
      onward.pipe(socket);
    });
    return server.listen(listen);
  }

  private requestDoor(entrance: Entrance): http.Server {
    const { door, listen, upstream } = entrance;
    const server = http.createServer(async (request, response) => {
      const chunks: Buffer[] = [];
      let fault: Fault | undefined;
      let record: Published | Sent | undefined;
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
          if (this.faults.some((one) => one.door === door))
            fault = this.meet(
              {
                door,
                method: request.method ?? "",
                path: request.url ?? "/",
                body,
                pod: await this.podAt(door, request.socket.remoteAddress),
              },
              String(request.headers["idempotency-key"] ?? "")
            );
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

type Asked = { verb: string; issue: string; order?: Order; door?: string; before: string };
async function turn(through: PassThrough, asked: Asked): Promise<unknown> {
  const { verb, issue, order, door, before } = asked;
  const stands = through.entrances.find(({ door }) => door === "dispatch")?.upstream.hostname;
  if (stands !== before)
    throw new Error(`the pass-through stands before ${stands}, not before ${before}`);
  if (verb === "on" && order) await through.on(order);
  if (verb === "off") through.off(issue, door);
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
    return new Map(found.map((pod) => [pod.ip, pod]));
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
  const { out, err, code } = await commandResult(argv, env, input);
  if (code !== 0)
    throw new Error(`${argv.slice(0, 6).join(" ")}: exit ${code}: ${err.trim().slice(0, 600)}`);
  return out;
}

async function commandResult(
  argv: string[],
  env?: Record<string, string | undefined>,
  input?: string
) {
  const stdin = input === undefined ? "ignore" : Buffer.from(input);
  const child = Bun.spawn(argv, { stdin, stdout: "pipe", stderr: "pipe", env });
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { out, err, code };
}

type CommandResult = { out: string; err: string; code: number };

function kubectlWith(input: string | undefined, ...args: string[]): Promise<string> {
  return kubectlIn(required("AGENT_STAGING_NAMESPACE"), input, ...args);
}
async function kubectlIn(
  namespace: string,
  input: string | undefined,
  ...args: string[]
): Promise<string> {
  const context = process.env.AGENT_STAGING_CONTEXT;
  if (targetMode() === "scratch" && !context?.startsWith("kind-"))
    throw new Error(
      `AGENT_STAGING_CONTEXT is ${context ?? "not set"}, want the kind cluster of this copy`
    );
  const cluster = context ? ["--context", context] : ["--kubeconfig", "/dev/null"];
  return run(["kubectl", ...cluster, "--namespace", namespace, ...args], undefined, input);
}
function kubectl(...args: string[]): Promise<string> {
  return kubectlWith(undefined, ...args);
}

type ContainerEnv = { name: string; value?: string; valueFrom?: unknown };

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
    serviceAccountName?: string;
    containers?: {
      name: string;
      image?: string;
      env?: ContainerEnv[];
      readinessProbe?: { periodSeconds?: number; failureThreshold?: number };
    }[];
  };
  status?: {
    podIP?: string;
    phase?: string;
    containerStatuses?: {
      name: string;
      ready: boolean;
      restartCount: number;
      imageID?: string;
      containerID?: string;
      state?: { running?: { startedAt?: string } };
    }[];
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
    live:
      item.metadata.deletionTimestamp === undefined &&
      !["Succeeded", "Failed"].includes(item.status?.phase ?? ""),
  };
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

function sessionOf(work: Workflow, agent: string, role?: string): string | null {
  const named = work.attempts
    .filter((attempt) => !role || attempt.definition.role === role)
    .flatMap((attempt) => attempt.launches)
    .filter((launch) => launch.agent_key === agent && launch.session);
  return (named.findLast((launch) => !launch.ended_at) ?? named.at(-1))?.session ?? null;
}

class AmbiguousAgent extends Error {}

function rolesOfAgent(work: Workflow, key: string): string[] {
  return work.attempts
    .filter(({ launches }) => launches.some(({ agent_key }) => agent_key === key))
    .map(({ definition }) => definition.role);
}

function checkAgentRole(key: string, roles: string[]) {
  if (new Set(roles).size > 1)
    throw new AmbiguousAgent(`agent key ${key} belongs to several roles, so name the role`);
}

function sessionsOf(
  work: Workflow,
  name: string,
  byRole: boolean
): { all: string[]; runs: boolean } {
  const launches = work.attempts
    .filter((attempt) => !byRole || attempt.definition.role === name)
    .flatMap((attempt) => attempt.launches)
    .filter((launch) => (byRole || launch.agent_key === name) && launch.session);
  return {
    all: [...new Set(launches.flatMap((launch) => launch.session || []))],
    runs: launches.some((launch) => !launch.ended_at),
  };
}

const legionRoles = [
  "architect",
  "planner",
  "implementer",
  "tester",
  "reviewer",
  "merger",
  "controller",
];

function namesRole(work: Workflow, name: string): boolean {
  return (
    legionRoles.includes(name) || work.attempts.some((attempt) => attempt.definition.role === name)
  );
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
  const keys = agentsIn(await workOf(issue), role);
  const processes = await processesOf(pod, issue);
  const [running, ...others] = programsIn(processes).filter((each) => keys.includes(each.agent) && each.role === role);
  if (others.length) throw new Error(`several agents of the ${role} run`);
  if (!running) throw new Error(`no agent of the ${role} runs`);
  return inPod(pod, "bun", "-e", copy(`${brokerKeys}/${running.agent}/key.pem`));
}

type Process = {
  pid: number;
  started?: string;
  claim?: string;
  parent: number;
  name: string;
  word: string;
  role: string;
  generation: number | null;
  agent: string;
  claude: boolean;
  hidden: boolean;
};
function processStat(pid: string, read: (path: string, encoding: "utf8") => string) {
  const stat = read(`/proc/${pid}/stat`, "utf8");
  const end = stat.lastIndexOf(")");
  const fields = stat.slice(end + 2).split(" ");
  return {
    state: fields[0],
    parent: Number(fields[1]),
    started: fields[19],
    name: stat.slice(stat.indexOf("(") + 1, end),
  };
}

function argument(args: string[], name: string) {
  const at = args.findLastIndex((arg) => arg === name || arg.startsWith(`${name}=`));
  return at < 0 ? undefined : args[at] === name ? args[at + 1] : args[at].slice(name.length + 1);
}

function listProcesses(
  statOf: typeof processStat,
  flag: typeof argument,
  { readdirSync, readFileSync } = require("node:fs")
) {
  const wanted = /^(LEGION_ROLE|LEGION_GENERATION|XDG_STATE_HOME|CLAUDE_CONFIG_DIR)=/;
  const found = [];
  let seen = false;
  for (const pid of readdirSync("/proc").filter((name: string) => /^\d+$/.test(name))) {
    let stat: ReturnType<typeof processStat>;
    try {
      stat = statOf(pid, readFileSync);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") continue;
      throw new Error(`cannot identify process ${pid}`);
    }
    if ("ZX".includes(stat.state)) continue;
    let word = "";
    let settings: string[] = [];
    let claim: string | undefined;
    let generation: number | undefined;
    let hidden = false;
    try {
      const [, command, ...args] = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0");
      word = command ?? "";
      if (stat.name === "legion-harness" && word === "executor" && flag(args, "--harness-address")) {
        claim = flag(args, "--claim");
        generation = Number(flag(args, "--generation"));
        hidden = !claim || !Number.isSafeInteger(generation) || generation < 1;
        seen ||= !hidden;
      } else {
        const env: string[] = readFileSync(`/proc/${pid}/environ`, "utf8").split("\0");
        settings = env.filter((entry) => wanted.test(entry));
        seen ||= env.length > 1;
      }
      if (statOf(pid, readFileSync).started !== stat.started)
        throw new Error("process identity changed during inspection");
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT" && !claim && stat.name !== "legion-harness") continue;
      hidden = true;
    }
    found.push({ ...stat, pid: Number(pid), word, settings, claim, generation, hidden });
  }
  return seen || found.some(({ hidden }) => hidden) ? found : null;
}
const listing = `console.log(JSON.stringify((${listProcesses})(${processStat}, ${argument})))`;

type Listed = {
  pid: number;
  started?: string;
  claim?: string;
  generation?: number;
  parent: number;
  name: string;
  word: string;
  settings: string[];
  hidden: boolean;
};
function processesIn(text: string): Process[] {
  const listed = JSON.parse(text) as Listed[] | null;
  if (!listed) throw new Error("no process of the pod can be read");
  return listed.map(({ settings, generation: commandGeneration, ...process }) => {
    const env = new Map(
      settings.map((each) => [each.replace(/=.*/s, ""), each.replace(/^[^=]*=/, "")])
    );
    const home = env.get("CLAUDE_CONFIG_DIR") ?? env.get("XDG_STATE_HOME") ?? "";
    const generation = commandGeneration ?? Number(env.get("LEGION_GENERATION") ?? "");
    return {
      ...process,
      role: env.get("LEGION_ROLE") ?? "",
      generation: generation > 0 ? generation : null,
      agent: home.startsWith(`${stateDir}/`) ? home.slice(stateDir.length + 1).split("/")[0] : "",
      claude: env.has("CLAUDE_CONFIG_DIR"),
    };
  });
}

// Processes that serve an agent program and are no program: they are not counted as one.
const helpers = ["envoy-agent", "legion-toolwrap", "legion-toolreap"];
const harnessProgram = "legion-harness";
const isExecutor = ({ name, word }: Process) => name === harnessProgram && word === "executor";

function programsIn(processes: Process[]) {
  const agents = new Map<string, Process[]>();
  for (const each of processes) {
    if (each.agent === "") continue;
    const key = JSON.stringify([each.role, each.agent, each.generation]);
    agents.set(key, [...(agents.get(key) ?? []), each]);
  }
  return [...agents.values()].flatMap((own) => {
    const { agent } = own[0];
    const executors = own.filter(isExecutor);
    if (executors.length > 0) {
      if (executors.length !== 1) throw new Error("several executors run for one claim generation");
      const [executor] = executors;
      return [
        {
          role: executor.role,
          agent,
          program: harnessProgram,
          pids: executors.map(({ pid }) => pid),
          generation: executor.generation,
          processes: own.length,
        },
      ];
    }
    const legacy = own.filter(({ name }) => name !== harnessProgram);
    const below = (parent: number): Process[] => legacy.filter((each) => each.parent === parent);
    const tops = legacy.filter(
      (each) => !helpers.includes(each.name) && !legacy.some(({ pid }) => pid === each.parent)
    );
    if (tops.length === 0) return [];
    const claude = legacy.some((each) => each.claude);
    const leadsToOmp = (each: Process): boolean =>
      each.name === "omp" || below(each.pid).some(leadsToOmp);
    const omp: Process[] = [];
    for (let next = claude ? [] : tops.filter(leadsToOmp); next.length > 0; ) {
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
    const known = legacy.find((each) => each.role !== "") ?? legacy[0];
    return [
      {
        role: known.role,
        agent,
        program: claude
          ? "claude-code"
          : omp.length > 0
            ? "omp"
            : [...new Set(tops.map(({ name }) => name))].sort().join(", "),
        pids: program.map(({ pid }) => pid),
        generation: known.generation,
        processes: own.length,
      },
    ];
  });
}

const adapter = "/claude-agent-acp/dist/index.js";
type Program = {
  agent: string;
  role: string;
  generation: number | null;
  way: "v1" | "v2";
  claude: boolean;
  harness: boolean;
  pids: number[];
};
function startedIn(processes: Process[]): Program[] {
  const below = (top: Process): Process[] =>
    processes
      .filter(({ parent }) => parent === top.pid)
      .flatMap((each) => (["claude", "omp"].includes(each.name) ? [each] : below(each)));
  return processes.flatMap((top) => {
    const relayed = top.word.endsWith(adapter);
    const harness = isExecutor(top);
    const own = relayed || harness;
    if (top.agent === "" || (!own && top.word !== "worker-shim")) return [];
    const found = harness ? [] : below(top);
    if (!own && found.length === 0) return [];
    const { agent, role, generation } = top;
    return {
      agent,
      role,
      generation,
      way: own ? "v2" : "v1",
      claude: relayed || found.some(({ name }) => name === "claude"),
      harness,
      pids: [...(own ? [top.pid] : []), ...found.map(({ pid }) => pid)],
    };
  });
}

async function processesOf(pod: Pod, issue: string, claims?: Claim[]): Promise<Process[]> {
  const observed = processesIn(await inPod(pod, "bun", "-e", listing));
  return bindProcesses(observed, pod.uid, issue, claims ??
    (observed.some(({ claim }) => claim) ? await claimsOf("--issue", issue) : []));
}

function bindProcesses(observed: Process[], pod: string, issue: string, claims: Claim[]): Process[] {
  const hidden = observed.find((each) => each.hidden);
  if (hidden) throw new Error(`cannot identify process ${hidden.pid} in the pod`);
  const seen = new Set<string>();
  return observed.map((process) => {
    if (!process.claim) return process;
    const [claim, ...others] = claims.filter((entry) =>
      entry.token === process.claim && entry.generation === process.generation &&
      entry.locator?.sandbox?.podUid === pod);
    if (!claim || others.length || seen.has(claim.token))
      throw new Error("the pod does not hold one identifiable executor per claim generation");
    const agent = slotOf(claim, issue);
    if (!agent) throw new Error("the executor has no slot in this issue");
    seen.add(claim.token);
    return { ...process, role: claim.role, agent };
  });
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
  const [, key, slot] =
    /^legion-[a-z0-9]+-([a-z][a-z0-9]*-[0-9]+)-([a-z][a-z0-9-]{0,31})$/.exec(claim.token) ??
    [];
  return key === issue.toLowerCase() ? slot : undefined;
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

function claimsFor(claims: Claim[], issue: string, name: string, byRole: boolean): Claim[] {
  return claims.filter((claim) => (byRole ? claim.role === name : slotOf(claim, issue) === name));
}
function claimedBy(claims: Claim[], issue: string, name: string, byRole: boolean): string[] {
  return claimsFor(claims, issue, name, byRole).flatMap(({ session }) => session || []);
}

function startsIn(pod: string, issue: string, claims: Claim[], programs: Program[]) {
  const starts = programs.map((program) => {
    const [claim, ...others] = claims.filter(
      (each) =>
        slotOf(each, issue) === program.agent &&
        each.generation === program.generation &&
        each.locator?.sandbox?.podUid === pod &&
        (program.harness ? each.role === program.role : !program.role || each.role === program.role)
    );
    if (!claim || others.length > 0)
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

function agentsInPod(observed: Process[], pod: string, issue: string, work: Workflow, claims: Claim[]) {
  return programsIn(bindProcesses(observed, pod, issue, claims)).map((program) => {
    const [claim, ...others] = claims.filter((entry) =>
      entry.role === program.role && entry.generation === program.generation &&
      entry.locator?.sandbox?.podUid === pod && slotOf(entry, issue) === program.agent);
    if (others.length) throw new Error("several claims name this program in the pod");
    return {
      ...program,
      conversation: claim?.session || sessionOf(work, program.agent, program.role),
    };
  });
}

class EvidenceUnavailable extends Error {
  constructor(message: string) {
    super(`UNKNOWN ${message}`);
  }
}

async function executorRegistrations(id: string, pod: { uid: string; name: string }) {
  const dsnFile = process.env.LEGION_HARNESS_REGISTRATION_DSN_FILE ??
    required("LEGION_HARNESS_DSN_FILE");
  let dsn: string;
  try {
    dsn = readFileSync(dsnFile, "utf8").trim();
  } catch {
    throw new EvidenceUnavailable("cannot read the registration database address");
  }
  if (!dsn) throw new EvidenceUnavailable("the registration database address is empty");
  const namespace = required("AGENT_STAGING_NAMESPACE");
  let sql: InstanceType<typeof Bun.SQL> | undefined;
  try {
    sql = new Bun.SQL(dsn, { max: 1, connectionTimeout: 10 });
    return await sql.begin("read only", (tx) => tx`
      select e.incarnation::text as incarnation, extract(epoch from i.registered_at)::float8 as at
        from public.executors e join public.executor_incarnations i
          on i.incarnation = e.incarnation and i.executor_id = e.id
        where e.id = ${id} and i.host_ref = ${`pod:${pod.uid}`} and i.pod_namespace = ${namespace}
          and i.pod_name = ${pod.name} and i.container_name = 'roles' and e.expires_at > clock_timestamp()`);
  } catch {
    throw new EvidenceUnavailable(
      "cannot read executor registration metadata. The harness database needs the Stop migration (20261226213916) and read access to executors and executor_incarnations"
    );
  } finally {
    await sql?.close().catch(() => {});
  }
}

async function liveExecutor(pod: Pod, worker: Process) {
  if (!worker.claim || !worker.generation || !worker.started)
    throw new EvidenceUnavailable("the executor process has no claim, generation or start");
  const id = `${worker.claim}/${worker.generation}`;
  const [live, ...others] = await executorRegistrations(id, pod);
  if (!live || others.length || !sessionPattern.test(live.incarnation) || !Number.isFinite(live.at))
    throw new EvidenceUnavailable("no unique live executor registration matches the pod");
  return {
    id, incarnation: live.incarnation as string, registeredAt: live.at as number,
    pod: pod.uid, name: pod.name, generation: worker.generation, pid: worker.pid, started: worker.started,
  };
}

async function executorOf(issue: string, role: string) {
  const pod = await needPod(issue);
  const observed = async () => {
    const [active, ...others] = (await processesOf(pod, issue)).filter(
      (one) => isExecutor(one) && one.role === role
    );
    if (!active || others.length)
      throw new Error("UNKNOWN the pod has no unique executor for this role");
    return active;
  };
  const active = await observed();
  const registration = await liveExecutor(pod, active);
  const [current, where] = await Promise.all([observed(), needPod(issue)]);
  if (where.uid !== pod.uid || current.pid !== active.pid || current.started !== active.started ||
    current.claim !== active.claim || current.generation !== active.generation)
    throw new Error("UNKNOWN the executor changed while its registration was read");
  return registration;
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
        const id = one.uuid ?? (one.type === "session" ? undefined : one.id);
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
  let harness: History | null | undefined;
  const startsAt = async (pod: Pod) => {
    const starts = startsIn(pod.uid, issue, claims, startedIn(await processesOf(pod, issue, claims)));
    const wanted = starts.map(({ claim: { session, sessionFile = "" }, program }): Wanted => {
      if (session === "" || program.harness) return { glob: "", file: "" };
      if (!program.claude) return { glob: "", file: sessionFile };
      const home = `${stateDir.slice(1)}/${program.agent}/claude/projects`;
      return { glob: `${home}/*/${session}.jsonl`, file: "" };
    });
    const read = `${sessionsDatabase}\nawait (${readTalks})(${JSON.stringify(wanted)})`;
    const talks: ({ first: string; entries: number } | null)[] = JSON.parse(
      await inPod(pod, "bun", "-e", read)
    );
    // The harness's log of a session has no IDs: first is the time of its first event.
    for (const [at, { claim, program }] of starts.entries())
      if (program.harness && claim.session !== "") {
        harness ??= historyReader();
        if (!harness)
          throw new Error(`LEGION_HARNESS_BIN names no central harness to read ${claim.token}`);
        const events = await harness(claim.session);
        talks[at] = events?.[0] ? { first: events[0].at, entries: events.length } : null;
      }
    return starts.map(({ start, claim }, at) => ({
      ...start,
      conversation: talks[at] && { id: claim.session, ...talks[at] },
    }));
  };
  return (await Promise.all(pods.map(startsAt))).flat();
}

type SignalTarget = { pid: number; started: string };
type PodSignal = "SIGSTOP" | "SIGCONT" | "SIGKILL" | "SIGABRT";

function signalTargets(processes: Process[], pids: number[]): SignalTarget[] {
  return [...new Set(pids)].map((pid) => {
    const started = processes.find((each) => each.pid === pid)?.started;
    if (!started || !/^\d+$/.test(started)) throw new Error(`process ${pid} has no observed start`);
    return { pid, started };
  });
}

function sendSignals(
  targets: SignalTarget[], signal: PodSignal, statOf: typeof processStat, thawAfter = 0,
  containerStart?: string
) {
  const { readFileSync } = require("node:fs");
  const same = ({ pid, started }: SignalTarget) => {
    try {
      return Number.isSafeInteger(pid) && pid > 0 && statOf(String(pid), readFileSync).started === started;
    } catch {
      return false;
    }
  };
  if (containerStart !== undefined && !same({ pid: 1, started: containerStart }))
    throw new Error("the container process changed before the signal");
  if (signal !== "SIGCONT" && targets.some((target) => !same(target)))
    throw new Error("a target process changed before the signal");
  if (thawAfter > 0) {
    const args = JSON.stringify(targets);
    const retry = `await Bun.sleep(${thawAfter * 1000}); (${String(sendSignals)})(${args},"SIGCONT",${statOf},0,${JSON.stringify(containerStart)})`;
    Bun.spawn(["bun", "-e", retry], { stdin: "ignore", stdout: "ignore", stderr: "ignore", detached: true }).unref();
  }
  for (const target of targets) {
    if (same(target)) process.kill(target.pid, signal);
    else if (signal !== "SIGCONT") throw new Error("a target process changed before the signal");
  }
}

async function signalPod(pod: Pod, processes: Process[], pids: number[], signal: PodSignal, thawAfter = 0) {
  const recorded: PodItem = JSON.parse(await kubectl("get", "pod", pod.name, "-o", "json"));
  if (recorded.metadata.uid !== pod.uid) throw new NothingEnded("the pod changed before the signal");
  const targets = signalTargets(processes, pids);
  const [container] = signalTargets(processes, [1]);
  const command = `(${sendSignals})(${JSON.stringify(targets)},${JSON.stringify(signal)},${processStat},${thawAfter},${JSON.stringify(container.started)})`;
  await inPod(pod, "bun", "-e", command);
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
  const [claim, ...others] = claims.filter((each) => each.token === token && each.generation === generation);
  if (!claim || others.length) throw new NothingEnded(`${issue} has no unique start ${generation} of ${token}`);
  const pod = pods.find(({ uid }) => uid === claim.locator?.sandbox?.podUid);
  if (!pod) throw new NothingEnded(`start ${generation} of ${token} does not run`);
  const processes = await processesOf(pod, issue, claims);
  const [program, ...duplicates] = startedIn(processes).filter((each) =>
    each.agent === slotOf(claim, issue) && each.generation === generation && (!each.role || each.role === claim.role));
  if (!program || duplicates.length) throw new NothingEnded(`start ${generation} of ${token} has no unique program`);
  const only = claim.role === "controller" ? [] : ["--issue", issue];
  const inTurn = async () => {
    const [now, ...duplicates] = (await claimsOf(...only)).filter((each) => each.token === token);
    if (duplicates.length || now?.generation !== generation || now.locator?.sandbox?.podUid !== pod.uid)
      throw new NothingEnded(`${token} has another start by now`);
    return now.inTurn;
  };
  while (Date.now() < until) {
    if (await inTurn()) {
      await Bun.sleep(200);
      continue;
    }
    let ends = false;
    await signalPod(pod, processes, program.pids, "SIGSTOP", 30);
    try {
      ends = !(await inTurn());
    } finally {
      await signalPod(pod, processes, program.pids, ends ? "SIGKILL" : "SIGCONT");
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
  kind: "message" | "call" | "result" | "answer" | "tool_started" | "model_error";
  name: string;
  text: string | null;
  status?: string;
  exitCode?: number;
  diagnostic?: string;
  source?: string;
  child?: string;
  session?: string;
  seq?: number;
  executor?: string;
  executorIncarnation?: string;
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

type HarnessItem = {
  type?: string;
  role?: string;
  content?: string | { text?: string }[];
  call_id?: string;
  name?: string;
  arguments?: string;
};
type HarnessEvent = {
  seq: number;
  kind: string;
  at: string;
  body?: {
    items?: HarnessItem[];
    call_id?: string;
    executor_id?: string;
    executor_incarnation?: string;
    status?: string;
    exit_code?: number;
    refused?: boolean;
    source?: string;
    delivery_id?: string;
    fault?: { detail?: string };
    result?: { isError?: boolean; content?: { text?: string }[] };
  };
};
type HarnessPage = { events: HarnessEvent[]; next: number };
type History = (session: string) => Promise<HarnessEvent[] | null>;
const harnessReader = "agent-staging@staging.invalid";
const historyRequestId = 2;
const sessionPattern = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;

// The inputs of a session are messages, its model's replies answers and calls, and its tools'
// results results. A call's text is its arguments as JSON, as Claude Code's is its input.
function harnessLines(events: HarnessEvent[], session?: string): Line[] {
  const tools = new Map<string, string>();
  const lines: Line[] = [];
  for (const { seq, kind, at: written, body } of events) {
    const ms = Date.parse(written.replace(/(\.\d{3})\d+/, "$1"));
    const at = Number.isNaN(ms) ? null : ms / 1000;
    const coordinates = session === undefined ? {} : { session, seq };
    if (kind === "tool_started") {
      const id = body?.call_id ?? "";
      lines.push({
        at,
        id,
        kind,
        name: tools.get(id) ?? "",
        text: null,
        ...coordinates,
        executor: body?.executor_id,
        executorIncarnation: body?.executor_incarnation,
      });
      continue;
    }
    if (kind === "model_reply" && body?.fault) {
      lines.push({
        at,
        id: String(seq),
        kind: "model_error",
        name: "",
        text: body.fault.detail ?? "",
        ...coordinates,
      });
      continue;
    }
    if (kind === "tool_result") {
      const id = body?.call_id ?? "";
      const ended = body?.status ?? "unknown";
      const status =
        ended === "ok" &&
        (!body?.result || body.result.isError || body.refused || (body.exit_code ?? 0) !== 0)
          ? "error"
          : ended;
      const output = (body?.result?.content ?? []).map((piece) => piece.text ?? "").join("\n");
      const evidence = status === "ok" ? { text: output } : { text: null, diagnostic: output };
      lines.push({
        at,
        id,
        kind: "result",
        name: tools.get(id) ?? "",
        status,
        ...(body?.exit_code === undefined ? {} : { exitCode: body.exit_code }),
        ...evidence,
        ...coordinates,
      });
      continue;
    }
    if (kind !== "input" && kind !== "model_reply") continue;
    for (const item of body?.items ?? [])
      if (kind === "model_reply" && item.type === "function_call") {
        const id = item.call_id ?? "";
        const name = item.name ?? "";
        tools.set(id, name);
        let text = JSON.stringify(item.arguments ?? "");
        try {
          text = JSON.stringify(JSON.parse(item.arguments ?? ""));
        } catch {}
        lines.push({ at, id, kind: "call", name, text, ...coordinates });
      } else if (item.type === "message" && (kind === "input" || item.role === "assistant")) {
        const parts =
          typeof item.content === "string" ? [{ text: item.content }] : (item.content ?? []);
        const said = kind === "input" ? "message" : "answer";
        for (const { text } of parts)
          if (text !== undefined) {
            const delivery = body?.delivery_id;
            const child = delivery?.startsWith("child-end:")
              ? delivery.slice("child-end:".length)
              : undefined;
            const source =
              kind === "input" && body?.source === "child_end"
                ? { source: "child_end", child }
                : {};
            lines.push({
              at,
              id: String(seq),
              kind: said,
              name: "",
              text,
              ...source,
              ...coordinates,
            });
          }
      }
  }
  return lines;
}

// Every event of one session: a page holds at most 500 from `from` on, and `next` is where the next
// page starts, or 0 at the head of the log. null: the harness holds no such session.
async function historyOf(
  page: (from: number) => Promise<HarnessPage | null>
): Promise<HarnessEvent[] | null> {
  const events: HarnessEvent[] = [];
  for (let from = 1; from !== 0; ) {
    const got = await page(from);
    if (!got) {
      if (from === 1) return null;
      throw new Error(`the harness lost the session after page ${from}`);
    }
    const { events: more, next } = got;
    if (next !== 0 && next <= from)
      throw new Error(`the harness names page ${next} after page ${from}`);
    events.push(...more);
    from = next;
  }
  return events;
}

function pageIn({ out, code }: CommandResult): HarnessPage | null {
  const responses = out.split("\n").flatMap((line) => {
    try {
      const message = JSON.parse(line);
      return message?.jsonrpc === "2.0" && message.id === historyRequestId && !message.method
        ? [message]
        : [];
    } catch {
      return [];
    }
  });
  if (responses.length === 1) {
    const [{ error, result }] = responses;
    if (
      code === 1 &&
      error?.code === -32002 &&
      error.data?.code === "session_not_found" &&
      result === undefined
    )
      return null;
    if (
      code === 0 &&
      error === undefined &&
      Array.isArray(result?.events) &&
      result.events.every(
        (event: HarnessEvent | null) =>
          event &&
          Number.isSafeInteger(event.seq) &&
          typeof event.at === "string" &&
          typeof event.kind === "string"
      ) &&
      Number.isSafeInteger(result.next) &&
      result.next >= 0
    )
      return result;
  }
  throw new Error(`the harness did not answer the reading of the history (exit ${code})`);
}

const harnessSettings = [
  "LEGION_HARNESS_BIN",
  "LEGION_HARNESS_DSN_FILE",
  "LEGION_HARNESS_MODELS_FILE",
  "LEGION_HARNESS_AGENTS_DIR",
];

function gatewayOf(env: Record<string, string | undefined>): string[] | null {
  const [program, dsn, models, agents] = harnessSettings.map((name) => env[name] ?? "");
  if ([program, dsn, models, agents].every((value) => value === "")) return null;
  const unset = harnessSettings.filter((name) => !env[name]);
  if (unset.length > 0) throw new Error(`the central harness is named without ${unset.join(", ")}`);
  const actor = ["--stdio-actor", `person:${harnessReader}`, "--operator", harnessReader];
  const log = ["--postgres-dsn-file", dsn, "--models-file", models, "--agents-dir", agents];
  const reader = [program, "gateway", "--stdio", ...actor, ...log];
  const agent = reader.map((word) => `'${word.replaceAll("'", "'\\''")}'`).join(" ");
  return [program, "client", "--legion", "--agent", agent];
}

function historyReader(env: Record<string, string | undefined> = process.env): History | null {
  const gateway = gatewayOf(env);
  if (!gateway) return null;
  return async (session) => {
    if (!sessionPattern.test(session)) throw new Error(`${session} is no session of the harness`);
    return historyOf(async (from) => {
      const asked = JSON.stringify({ sessionId: session, from, to: Number.MAX_SAFE_INTEGER });
      return pageIn(await commandResult([...gateway, `_dev.theorem.legion/history ${asked}`]));
    });
  };
}

// The sessions of a role: those of its launches, and while none of them runs, those of its claims
// too. While the daemon cannot answer, Dispatch's sessions alone, if it has any.
async function roleSessions(
  work: Workflow,
  name: string,
  byRole: boolean,
  claimed: () => Promise<string[]>
): Promise<string[]> {
  if (!byRole) checkAgentRole(name, rolesOfAgent(work, name));
  const { all, runs } = sessionsOf(work, name, byRole);
  const more = runs && byRole
    ? []
    : await claimed().catch((error) => {
        if (!byRole && !(error instanceof AmbiguousAgent))
          throw new Error(`cannot verify the role of agent key ${name}; name the role`);
        if (all.length === 0 || error instanceof AmbiguousAgent) throw error;
        return [];
      });
  return runs ? all : [...new Set([...all, ...more])];
}

// A store of conversations: for each session that it is asked for, the session's lines, or null
// when the store does not hold it.
type Store = (sessions: string[]) => Promise<(Line[] | null)[]>;

// Each session of a role is read where it is: Claude Code's files of the role's agents on the pod's
// disk, then Oh My Pi's stored sessions, then the central harness's log. Each store is asked only
// for the role's sessions that no store before it holds. The role's backend is not asked, so a role
// that moved to another backend is read on both, also while the daemon is down.
async function conversationFrom(disk: [string, string][], sessions: string[], stores: Store[]) {
  const files = new Map<string, [string, string][]>();
  for (const file of disk) {
    const session = file[0]
      .split("/")
      .at(-1)
      ?.replace(/\.jsonl$/, "");
    if (session && sessions.includes(session) && file[0].endsWith(".jsonl"))
      files.set(session, [...(files.get(session) ?? []), file]);
  }
  let rest = sessions.filter((session) => !files.has(session));
  const parts = [...files.values()].map(conversationIn);
  for (const store of stores) {
    if (rest.length === 0) break;
    const asked = rest;
    const found = await store(asked);
    parts.push(...found.filter((lines): lines is Line[] => lines !== null));
    rest = asked.filter((_, at) => found[at] === null);
  }
  return {
    lines: parts.length === 1 ? parts[0] : inOrder(parts),
    read: parts.length,
    missing: rest,
  };
}

async function storedOf(pod: Pod, sessions: string[]): Promise<(Line[] | null)[]> {
  const read = `${sessionsDatabase}\nawait (${readStored})(${JSON.stringify(sessions)})`;
  const text = await inPod(pod, "bun", "-e", read).catch((error) => {
    if (!String(error).includes("no process names the database")) throw error;
    return undefined;
  });
  if (text === undefined) return sessions.map(() => null);
  const texts: (string | null)[] = JSON.parse(text);
  if (
    !Array.isArray(texts) ||
    texts.length !== sessions.length ||
    texts.some((text) => text !== null && typeof text !== "string")
  )
    throw new Error("the database did not give one answer per session");
  return texts.map((text) => (text ? storedIn(text) : null));
}

function tryStore(name: string, read: Store, why: string[]): Store {
  return async (sessions) => {
    try {
      return await read(sessions);
    } catch (error) {
      why.push(`${name}: ${error}`);
      return sessions.map(() => null);
    }
  };
}

async function loggedOf(
  sessions: string[],
  why: string[],
  failures = why
): Promise<(Line[] | null)[]> {
  const history = historyReader();
  if (!history) {
    why.push("LEGION_HARNESS_BIN does not name a central harness, so nobody asked one");
    return sessions.map(() => null);
  }
  return await Promise.all(
    sessions.map(async (session) => {
      if (!sessionPattern.test(session)) return null;
      try {
        const events = await history(session);
        return events && harnessLines(events, session);
      } catch (error) {
        failures.push(`the central harness could not read ${session}: ${error}`);
        return null;
      }
    })
  );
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
      texts.push(text ?? null);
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
        serviceAccountName?: string;
        containers: {
          name?: string;
          image?: string;
          env?: ContainerEnv[];
          volumeMounts?: { name: string; mountPath: string }[];
        }[];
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

type Config = {
  acp_roles?: string[] | null;
  worker_backends?: Record<string, string> | null;
};
function rolesIn(text: string): string[] {
  return (Bun.YAML.parse(text) as Config).acp_roles ?? [];
}

function immovable(text: string, roles: string[]): string[] {
  const { worker_backends: programs } = Bun.YAML.parse(text) as Config;
  return roles.filter((role) => !["claude", "omp"].includes(programs?.[role] ?? "omp"));
}

const ownLine = " # agent-staging";
function withRoles(text: string, roles: string[]): string {
  if (new Set(roles).size !== roles.length) throw new Error("acp_roles names a role twice");
  if (roles.some((role) => !/^[a-z][a-z0-9-]*$/.test(role)))
    throw new Error("a role must use lowercase letters, digits and dashes");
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

// The one line `  ROLE: PROGRAM` of the block worker_backends, as the deployment writes it (one
// line for each role). Every other byte stays, so writing the old program back gives the old text.
function withBackend(text: string, role: string, program: string): string {
  if (!/^[a-z][a-z0-9-]*$/.test(role) || !/^[a-z][a-z0-9-]*$/.test(program))
    throw new Error(
      `the role ${role} or the program ${program} is not lowercase letters, digits and dashes`
    );
  const before = Bun.YAML.parse(text) as Config;
  const block = /^worker_backends:\n((?:[ \t]+.*\n)*)/m.exec(text);
  const lines = block?.[1].split("\n").slice(0, -1) ?? [];
  const line = new RegExp(`^(  ${role}: *)[a-z][a-z0-9-]*$`);
  const at = lines.findIndex((entry) => line.test(entry));
  if (!block || at < 0)
    throw new Error(
      `worker_backends in ${configKey} has no line of its own for ${role}; only such a line is changed`
    );
  lines[at] = lines[at].replace(line, (_, prefix) => `${prefix}${program}`);
  const written = lines.map((line) => `${line}\n`).join("");
  const next = text.replace(block[0], () => `worker_backends:\n${written}`);
  const after = Bun.YAML.parse(next) as Config;
  const rest = (config: Config) =>
    JSON.stringify({ ...config, worker_backends: { ...config.worker_backends, [role]: null } });
  if (after.worker_backends?.[role] !== program || rest(after) !== rest(before))
    throw new Error(`the backend of ${role} cannot be written into ${configKey}`);
  return next;
}

function changed(
  map: ConfigMap,
  edit: (text: string) => string
): { manager: string; map: ConfigMap } {
  const { managedFields = [], ...metadata } = map.metadata;
  const [manager, ...others] = managedFields
    .filter((each) => each.operation === "Apply" && each.fieldsV1?.["f:data"]?.[`f:${configKey}`])
    .map((each) => each.manager);
  if (!manager || others.length > 0)
    throw new Error(`${metadata.name} has no single owner that applies ${configKey}`);
  const data = { ...map.data, [configKey]: edit(map.data[configKey]) };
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

// Writes the edit of legion.yaml with the field manager that applied it, and checks what is there.
async function writeConfig(edit: (text: string) => string) {
  const { manager, map } = changed(await configOfDaemon(), edit);
  const check = `${findConfig}
    set -eu
    umask 077
    scratch=$(mktemp -d)
    trap 'find "$scratch" -depth -delete' EXIT
    original=$(realpath -ms -- "$f")
    parent=\${original%/*}
    exclude=\${original##*/}
    mkdir -p -- "$scratch$parent"
    while :; do
      pattern=$(printf '%s' "$exclude" | sed 's/[][?*\\\\]/\\\\&/g')
      find -H "\${parent:-/}" -mindepth 1 -maxdepth 1 ! -name "$pattern" \\
        -exec ln -s --target-directory="$scratch$parent" -- {} +
      [ -n "$parent" ] || break
      exclude=\${parent##*/}
      parent=\${parent%/*}
    done
    cat >"$scratch$original"
    legion config check --config "$scratch$original"`;
  await kubectlWith(map.data[configKey], "exec", "-i", daemonName(), "--", "sh", "-c", check);
  const how = ["--server-side", "--force-conflicts", "--field-manager", manager];
  await kubectlWith(JSON.stringify(map), "apply", ...how, "--filename", "-");
  if ((await configOfDaemon()).data[configKey] !== map.data[configKey])
    throw new Error(`${map.metadata.name} does not have what was written`);
}

async function setRoles(roles: string[], lose?: string) {
  const database = lose && readFileSync(required("AGENT_STAGING_DATABASE"), "utf8").trim();
  if (database === "") throw new Error("AGENT_STAGING_DATABASE names an empty file");
  await writeConfig((text) => withRoles(text, roles));
  if (!lose || !database) return turnDaemon("restart");
  try {
    await turnDaemon("stop");
    await loseTasks(lose, database);
  } finally {
    await turnDaemon("start");
  }
}

type EnrollmentPod = { uid: string; account: string };
type EnrollmentIdentity = EnrollmentPod & { enrollment: string };
type ExecutorEnrollment = EnrollmentIdentity & {
  registration: { id: string; incarnation: string; registeredAt: number };
};
type KeeperReady = { executorListen: string; enrollmentId: string; leaseEnd: string };
type BrokerLog = Record<string, unknown>;
type TimedLog = BrokerLog & { at: number };
const centralAccount = "system:serviceaccount:legion:central-harness";
const daemonAccounts = [
  "system:serviceaccount:legion:legion-daemon",
  "system:serviceaccount:legion:legion-infra-daemon",
];
const enrollmentVerified = "broker: verified a harness enrollment";
const enrollmentRefused = "broker: a harness enrollment proof was refused";

class EnrollmentRejected extends Error {}

async function enrollmentEvidence<T>(reason: string, read: () => Promise<T>): Promise<T> {
  try {
    return await read();
  } catch (error) {
    if (error instanceof EvidenceUnavailable || error instanceof EnrollmentRejected) throw error;
    throw new EvidenceUnavailable(reason);
  }
}

function enrollmentInput(name: string) {
  const value = process.env[name];
  if (!value) throw new EvidenceUnavailable(`${name} is not set`);
  return value;
}

const rolesLogKeys: Record<string, true> = {
  msg: true,
  message: true,
  enrollment: true,
  lease_expires_at: true,
  executor_id: true,
  incarnation: true,
  enrollment_id: true,
  pod_uid: true,
  broker_epoch: true,
};

function rolesLogFields(line: string): BrokerLog {
  try {
    return JSON.parse(line) ?? {};
  } catch {
    const fields: BrokerLog = {};
    for (const [, key, value] of line.matchAll(/(?:^|\s)([^=\s]+)=("(?:[^"\\]|\\.)*"|\S*)/g)) {
      if (!Object.hasOwn(rolesLogKeys, key)) continue;
      if (Object.hasOwn(fields, key)) return {};
      fields[key] = value.startsWith('"') ? JSON.parse(value) : value;
    }
    return fields;
  }
}

function timestamped(log: string, fields: (line: string) => BrokerLog) {
  return log.split("\n").flatMap((line) => {
    const gap = line.indexOf(" ");
    const at = Date.parse(line.slice(0, gap));
    return Number.isFinite(at) ? [{ ...fields(line.slice(gap + 1)), at }] : [];
  });
}

function rolesLogOf(log: string, started: number) {
  return timestamped(log, rolesLogFields).filter(({ at }) => at >= started);
}

function keeperEnrollment(roles: TimedLog[], ready: KeeperReady, now: number) {
  const end = Date.parse(ready.leaseEnd);
  if (!ready.enrollmentId || !ready.executorListen || !Number.isFinite(end) || end <= now)
    throw new EvidenceUnavailable("the keeper has no current unexpired ready lease");
  const keeper = roles.filter(({ at }) => at <= now);
  const message = (entry: BrokerLog) => entry.msg ?? entry.message;
  const live = keeper.findLastIndex((entry) =>
    message(entry) === "cipherclient: the pod's enrollment is live" ||
    message(entry) === "cipherclient: the pod enrolled again");
  if (live < 0 || keeper[live].enrollment !== ready.enrollmentId)
    throw new EvidenceUnavailable("the current keeper enrollment is absent from its container log");
  const later = keeper.slice(live + 1).filter(({ enrollment }) => enrollment === ready.enrollmentId);
  if (later.some((entry) => typeof message(entry) === "string" &&
    String(message(entry)).startsWith("cipherclient: the broker holds the pod's enrollment no longer")))
    throw new EnrollmentRejected("the keeper lost its current enrollment");
  const renewed = later
    .filter((entry) => message(entry) === "cipherclient: the pod's enrollment was renewed")
    .map((entry) => Date.parse(String(entry.lease_expires_at)));
  if (renewed.length < 2 ||
    renewed.some((lease, index) => !Number.isFinite(lease) || (index > 0 && lease <= renewed[index - 1])))
    throw new EvidenceUnavailable("the keeper did not show two increasing renewals of its current enrollment");
  if (renewed.at(-1) !== Math.floor(end / 1000) * 1000)
    throw new EvidenceUnavailable("the keeper ready lease differs from its latest renewal");
  return { enrollment: ready.enrollmentId, since: keeper[live].at, renewals: renewed.length };
}

function enrollmentFrom(
  claim: string,
  broker: BrokerLog[],
  roles: TimedLog[],
  central: EnrollmentIdentity & { since: number; renewals: number },
  executor: ExecutorEnrollment,
  daemon: string,
  from: number,
  now: number
) {
  if (broker.length === 0) throw new EvidenceUnavailable("the broker log is empty");
  const own = broker.filter((entry) => entry.claim === claim && typeof entry.at === "number" &&
    entry.at >= from && entry.at <= now);
  if (own.some((entry) => entry.message === enrollmentRefused))
    throw new EvidenceUnavailable("the broker logged an unclassified enrollment proof error for this claim");
  const verified = (entry: BrokerLog, pod: EnrollmentIdentity, verifier: string) =>
    entry.message === enrollmentVerified && verifier === entry.verifier &&
    pod.account === entry.service_account && pod.uid === entry.pod_uid &&
    pod.enrollment !== "" && pod.enrollment === entry.enrollment;
  if (!own.some((entry) => verified(entry, central, daemon) && Number(entry.at) >= central.since))
    throw new EvidenceUnavailable("the broker did not verify the current keeper enrollment of this harness pod");
  const { id, incarnation, registeredAt } = executor.registration;
  const [admission, ...others] = roles.filter((entry) =>
    (entry.msg ?? entry.message) === "executor admitted" &&
    entry.executor_id === id && entry.incarnation === incarnation);
  if (!admission || others.length)
    throw new EvidenceUnavailable("the roles log does not show one admission for the current executor registration");
  const epoch = admission.broker_epoch;
  if (admission.enrollment_id !== executor.enrollment || admission.pod_uid !== executor.uid ||
    admission.at < Math.floor(registeredAt * 1000) || admission.at > now ||
    !(typeof epoch === "number" || typeof epoch === "string" && /^\d+$/.test(epoch)) ||
    !Number.isSafeInteger(Number(epoch)) || Number(epoch) <= 0)
    throw new EvidenceUnavailable("the executor admission does not match the current enrollment and registration");
  // Admission binds the verified connection to the committed incarnation. The broker verified it before the commit.
  if (!own.some((entry) =>
    verified(entry, executor, central.account) && Number(entry.at) <= admission.at))
    throw new EvidenceUnavailable("the broker did not verify the admitted enrollment of this executor pod");
  return {
    enrollment: central.enrollment,
    renewals: central.renewals,
    harnessPod: central.uid,
    executorPod: executor.uid,
  };
}

function servingContainer(pod: PodItem, name: string) {
  const [container, ...others] = (pod.status?.containerStatuses ?? []).filter((entry) => entry.name === name);
  const startedAt = container?.state?.running?.startedAt ?? "";
  if (pod.metadata.deletionTimestamp || !pod.metadata.uid || pod.status?.phase !== "Running" ||
    !pod.status.conditions?.some((condition) => condition.type === "Ready" && condition.status === "True") ||
    !container?.ready || others.length || !container.containerID || !Number.isFinite(Date.parse(startedAt)))
    throw new EvidenceUnavailable("the required container is not currently serving");
  return { ...container, startedAt };
}

function brokerSettings(env: ContainerEnv[] = []) {
  const read = (name: string) => {
    const [one, ...others] = env.filter((entry) => entry.name === name);
    if (others.length > 0) throw new EnrollmentRejected(`${name} is declared more than once`);
    if (!one?.value || one.valueFrom || one.value.includes("$"))
      throw new EvidenceUnavailable(`${name} does not have one literal value`);
    return one.value;
  };
  const verifiers = read("BROKER_HARNESS_ENROLLMENT_VERIFIERS").trim().split(/\s+/).sort();
  const logins = read("BROKER_SERVICE_LOGINS").trim().split(/\s+/).sort();
  const bindings = logins.map((entry) => entry.split("="));
  const harnessLogins = logins.filter((_, index) => {
    const [service, account] = bindings[index];
    return service === "legion-harness" || account === centralAccount;
  });
  if (JSON.stringify(verifiers) !== JSON.stringify([...daemonAccounts, centralAccount].sort()) ||
    new Set(bindings.map(([, account]) => account)).size !== bindings.length ||
    harnessLogins.length !== 1 || harnessLogins[0] !== `legion-harness=${centralAccount}=dispatch-stg`)
    throw new EnrollmentRejected("the broker has conflicting enrollment verifier or service login settings");
  return JSON.stringify({ verifiers, logins });
}

async function brokerEnrollmentLogs(since?: string) {
  const namespace = enrollmentInput("AGENT_STAGING_BROKER_NAMESPACE");
  const image = /(?:^|@)(sha256:[a-f0-9]{64})$/.exec(enrollmentInput("AGENT_STAGING_BROKER_IMAGE"))?.[1];
  if (!image) throw new EvidenceUnavailable("AGENT_STAGING_BROKER_IMAGE must identify an immutable broker image digest");
  const broker = (...args: string[]) =>
    enrollmentEvidence(
      args[0] === "logs" ? "cannot read the broker replica log" : "cannot read the broker deployment or replicas",
      () => kubectlIn(namespace, undefined, ...args)
    );
  const deploy: Deployment = JSON.parse(
    await broker("get", "deployment/envoy-broker", "-o", "json")
  );
  const hasEnrollmentSetting = ({ env }: { env?: ContainerEnv[] }) =>
    env?.some(({ name }) => name === "BROKER_HARNESS_ENROLLMENT_VERIFIERS" || name === "BROKER_SERVICE_LOGINS");
  const [brokerContainer, ...otherContainers] = (deploy.spec.template?.spec?.containers ?? [])
    .filter(hasEnrollmentSetting);
  if (!brokerContainer?.name || otherContainers.length)
    throw new EvidenceUnavailable("the deployment does not identify one broker container");
  const settings = brokerSettings(brokerContainer.env);
  const selector = selectorOf(deploy);
  if (!selector) throw new EvidenceUnavailable("the broker deployment has no pod selector");
  const { items }: { items: PodItem[] } = JSON.parse(
    await broker("get", "pods", "--selector", selector, "-o", "json")
  );
  if (items.length === 0) throw new EvidenceUnavailable("no broker pods were found");
  const snapshots = await Promise.all(
    items.map(async (item) => {
      const { name, uid } = item.metadata;
      const [container, ...others] = (item.spec?.containers ?? []).filter(hasEnrollmentSetting);
      const running = servingContainer(item, brokerContainer.name);
      if (!container || others.length || container.name !== brokerContainer.name ||
        container.image !== brokerContainer.image || !running.imageID?.endsWith(image))
        throw new EvidenceUnavailable("a broker pod does not run the verified broker container and image");
      if (brokerSettings(container.env) !== settings)
        throw new EnrollmentRejected("a broker replica has different enrollment settings from the deployment");
      const raw = await broker("logs", name, "--container", brokerContainer.name,
        "--timestamps", since ? `--since-time=${since}` : "--since=30m");
      const lines = timestamped(raw, (line) => linesIn([line])[0] ?? {})
        .filter((entry: BrokerLog) => typeof entry.message === "string");
      if (lines.length === 0) throw new EvidenceUnavailable("a broker replica log is empty");
      const current: PodItem = JSON.parse(await broker("get", "pod", name, "-o", "json"));
      const after = servingContainer(current, brokerContainer.name);
      if (uid !== current.metadata.uid || running.containerID !== after.containerID || running.startedAt !== after.startedAt)
        throw new EvidenceUnavailable("a broker pod changed while its log was read");
      return { uid, starts: running.restartCount, containerID: running.containerID, lines };
    })
  );
  return {
    replicas: snapshots.map(({ uid, starts, containerID }) => ({ uid, starts, containerID })),
    log: snapshots.flatMap(({ lines }) => lines),
  };
}

function brokerEnrollmentURL() {
  const url = URL.parse(enrollmentInput("AGENT_STAGING_BROKER_URL"));
  if (!url) throw new EnrollmentRejected("AGENT_STAGING_BROKER_URL must name the broker origin");
  const privateFixture =
    targetMode() === "scratch" && url.protocol === "http:" && url.hostname === "127.0.0.1";
  if (
    (!privateFixture && url.protocol !== "https:") ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    url.pathname !== "/"
  )
    throw new EnrollmentRejected("AGENT_STAGING_BROKER_URL must name the broker origin");
  return url;
}

async function enrollmentRoute(
  url: URL,
  request: (url: URL, init: RequestInit) => Promise<Response> = fetch
) {
  const post = async (path: string) => {
    const response = await enrollmentEvidence("cannot reach the broker enrollment route", () =>
      request(new URL(path, url), {
        method: "POST",
        redirect: "manual",
        signal: AbortSignal.timeout(10_000),
      })
    );
    if (response.status === 429 || response.status >= 500)
      throw new EvidenceUnavailable("the broker enrollment route is unavailable");
    return response;
  };
  const control = await post("/v1/harness-enrollments-absent");
  if (control.status !== 404) throw new EnrollmentRejected("the control route did not return 404");
  const answer = await post(`/v1/harness-enrollments/acceptance-probe/${"A".repeat(43)}`);
  if (answer.status === 404) throw new EvidenceUnavailable("the broker enrollment route is unavailable");
  const body = await answer.json().catch(() => null);
  if (answer.status !== 401 || (body?.code ?? body?.error?.code) !== "ACCOUNT_TOKEN_INVALID")
    throw new EnrollmentRejected("the enrollment route did not refuse an unauthenticated request as expected");
}

async function enrollmentBaseline(issue: string, claim: string) {
  const at = new Date().toISOString();
  const { replicas, log } = await brokerEnrollmentLogs();
  if (
    log.some(
      (entry) =>
        entry.claim === claim &&
        (entry.message === enrollmentVerified || entry.message === enrollmentRefused)
    ) ||
    (await claimsOf("--issue", issue)).some((entry) => entry.token === claim)
  )
    throw new EnrollmentRejected("the enrollment control started after the claim appeared");
  await enrollmentRoute(brokerEnrollmentURL());
  return { issue, claim, at, replicas };
}

function executorEnrollment(
  worker: { pid: number; started: string; claim: string; generation: number },
  uid: string,
  broker: string,
  statOf: typeof processStat,
  flag: typeof argument
) {
  const { closeSync, constants, fstatSync, openSync, readFileSync, readSync, realpathSync } = require("node:fs");
  const proc = `/proc/${worker.pid}`;
  const same = () => {
    const stat = statOf(String(worker.pid), readFileSync);
    return stat.name === "legion-harness" && stat.started === worker.started && !/[ZX]/.test(stat.state);
  };
  try {
    if (!same()) throw new Error();
    const [, command, ...args] = readFileSync(`${proc}/cmdline`, "utf8").split("\0");
    const directory = `/run/legion-executor/${worker.claim}/${worker.generation}/enrollment`;
    if (command !== "executor" || !flag(args, "--harness-address") ||
      flag(args, "--claim") !== worker.claim || flag(args, "--generation") !== String(worker.generation) ||
      flag(args, "--pod-uid") !== uid || flag(args, "--enrollment-dir") !== directory ||
      realpathSync(directory) !== directory)
      throw new Error();
    const explicit = flag(args, "--broker-url");
    const injected = readFileSync(`${proc}/environ`, "utf8").split("\0")
      .filter((entry: string) => entry.startsWith("AGENT_SECRETS_URL="));
    if (injected.length !== 1 || injected[0] !== `AGENT_SECRETS_URL=${broker}` ||
      (explicit && explicit !== broker))
      throw new Error();
    const file = openSync(`${directory}/enrollment`, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    try {
      const info = fstatSync(file);
      const bytes = Buffer.alloc(257);
      if (!info.isFile() || info.size < 1 || info.size > 256 || (info.mode & 0o077) ||
        readSync(file, bytes, 0, info.size, null) !== info.size || !same())
        throw new Error();
      const enrollment = bytes.subarray(0, info.size).toString("utf8").trim();
      if (!/^[A-Za-z0-9_-]+$/.test(enrollment)) throw new Error();
      console.log(JSON.stringify({ enrollment, since: info.mtimeMs }));
    } finally {
      closeSync(file);
    }
  } catch {
    console.log("null");
  }
}

async function readExecutorEnrollment(pod: Pod, issue: string, claim: Claim, broker: string) {
  const [worker, ...others] = (await processesOf(pod, issue)).filter((entry) =>
    isExecutor(entry) && entry.claim === claim.token && entry.generation === claim.generation);
  if (!worker?.started || others.length)
    throw new EvidenceUnavailable("the issue pod has no unique live executor for this claim generation");
  const identity = { pid: worker.pid, started: worker.started, claim: claim.token, generation: claim.generation };
  const registration = await liveExecutor(pod, worker);
  const args = [identity, pod.uid, broker].map((value) => JSON.stringify(value));
  const check = `(${executorEnrollment})(${args.join(", ")}, ${processStat}, ${argument})`;
  const reading = await inPod(pod, "bun", "-e", check).catch(() => "null");
  const evidence = JSON.parse(reading) as { enrollment: string; since: number } | null;
  if (!evidence?.enrollment || !Number.isFinite(evidence.since))
    throw new EvidenceUnavailable("the current executor enrollment ID or injected broker URL cannot be verified");
  return { ...evidence, registration };
}

async function readEnrollment(issue: string, claim: string, harness: string, baselinePath: string) {
  const baseline = JSON.parse(readFileSync(baselinePath, "utf8")) as Awaited<
    ReturnType<typeof enrollmentBaseline>
  >;
  const from = Date.parse(baseline.at);
  if (baseline.issue !== issue || baseline.claim !== claim || !baseline.replicas?.length ||
    !Number.isFinite(from) || from > Date.now())
    throw new EnrollmentRejected("the enrollment baseline is not for this claim");
  const broker = brokerEnrollmentURL();
  const getCentral = async () =>
    JSON.parse(await kubectlIn("legion", undefined, "get", "pod", harness, "-o", "json")) as PodItem;
  const [where, claims, deploy, central] = await Promise.all([
    needPod(issue), claimsOf("--issue", issue), deploymentOfDaemon(), getCentral(),
  ]);
  if (central.spec?.serviceAccountName !== "central-harness")
    throw new EnrollmentRejected("the named harness pod does not run as central-harness");
  const container = process.env.AGENT_STAGING_HARNESS_CONTAINER ?? "roles";
  const running = servingContainer(central, container);
  const readyPath = enrollmentInput("AGENT_STAGING_HARNESS_READY_FILE");
  if (!readyPath.startsWith("/"))
    throw new EnrollmentRejected("AGENT_STAGING_HARNESS_READY_FILE must be an absolute path");
  const getReady = async () => {
    try {
      const { executorListen, enrollmentId, leaseEnd }: KeeperReady = JSON.parse(
        await kubectlIn("legion", undefined, "exec", harness, "--container", container, "--", "cat", readyPath));
      return { executorListen, enrollmentId, leaseEnd };
    } catch {
      throw new EvidenceUnavailable("the current roles ready file cannot be read");
    }
  };
  const [one, ...others] = claims.filter(
    (entry) => entry.token === claim && entry.locator?.sandbox?.podUid === where.uid);
  if (!one || others.length || !Number.isSafeInteger(one.generation) || one.generation < 1)
    throw new EvidenceUnavailable("the issue pod does not hold one generation of this claim");
  const namespace = enrollmentInput("AGENT_STAGING_NAMESPACE");
  const daemon = `system:serviceaccount:${namespace}:${deploy.spec.template?.spec?.serviceAccountName}`;
  if (!daemonAccounts.includes(daemon))
    throw new EnrollmentRejected("the daemon is not one of the enrollment verifiers");
  const getWorker = async () => JSON.parse(await kubectl("get", "pod", where.name, "-o", "json")) as PodItem;
  const [before, worker, ready] = await Promise.all([
    readExecutorEnrollment(where, issue, one, broker.origin), getWorker(), getReady(),
  ]);
  const servingWorker = servingContainer(worker, "roles");
  if (worker.metadata.uid !== where.uid || !worker.spec?.serviceAccountName)
    throw new EvidenceUnavailable("the executor pod identity changed");
  const [audit, log] = await Promise.all([
    brokerEnrollmentLogs(baseline.at),
    kubectlIn("legion", undefined, "logs", harness, "--container", container, "--timestamps", `--since-time=${running.startedAt}`),
  ]);
  if (baseline.replicas.length !== audit.replicas.length ||
    baseline.replicas.some(({ uid, starts, containerID }) =>
      !audit.replicas.some((item) => item.uid === uid && item.starts === starts && item.containerID === containerID)))
    throw new EvidenceUnavailable("the set of serving broker replicas changed after the baseline");
  const [after, current, currentWorker, currentReady] = await Promise.all([
    readExecutorEnrollment(where, issue, one, broker.origin), getCentral(), getWorker(), getReady(),
  ]);
  const currentRoles = servingContainer(current, container);
  if (current.metadata.uid !== central.metadata.uid ||
    currentRoles.containerID !== running.containerID || currentRoles.startedAt !== running.startedAt ||
    currentReady.enrollmentId !== ready.enrollmentId || currentReady.executorListen !== ready.executorListen)
    throw new EvidenceUnavailable("the keeper identity changed while enrollment was read");
  if (currentWorker.metadata.uid !== where.uid ||
    servingContainer(currentWorker, "roles").containerID !== servingWorker.containerID ||
    JSON.stringify(before) !== JSON.stringify(after))
    throw new EvidenceUnavailable("the executor identity changed while enrollment was read");
  const now = Date.now();
  const started = Date.parse(running.startedAt);
  const roles = rolesLogOf(log, started);
  const keeper = keeperEnrollment(roles, currentReady, now);
  return enrollmentFrom(claim, audit.log, roles,
    { ...keeper, uid: central.metadata.uid, account: centralAccount },
    { ...after, uid: where.uid, account: `system:serviceaccount:${namespace}:${worker.spec.serviceAccountName}` },
    daemon, from, now);
}

async function readOf(issue: string, what: string, role: string, child?: string): Promise<unknown> {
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
    case "executor":
      return executorOf(issue, role);
    case "agents": {
      const [pod, work] = await Promise.all([podOf(issue), workOf(issue)]);
      if (!pod) return [];
      const observed = processesIn(await inPod(pod, "bun", "-e", listing));
      const claims = await claimsOf("--issue", issue).catch((error) => {
        if (observed.some(({ claim }) => claim)) throw error;
        return [];
      });
      return agentsInPod(observed, pod.uid, issue, work, claims);
    }
    case "child":
    case "conversation": {
      const [pod, work] = await Promise.all([podOf(issue), workOf(issue)]);
      const byRole = namesRole(work, role);
      const agents = agentsIn(work, role);
      const why: string[] = pod ? [] : [`${issue} has no pod`];
      const failures: string[] = [];
      const claimed = async () => {
        const own = claimsFor(await claimsOf("--issue", issue), issue, role, byRole);
        if (!byRole)
          checkAgentRole(role, [...rolesOfAgent(work, role), ...own.map((claim) => claim.role)]);
        for (const claim of own) {
          const slot = slotOf(claim, issue);
          if (slot && /^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(slot) && !agents.includes(slot))
            agents.push(slot);
        }
        return own.flatMap(({ session }) => session || []);
      };
      const sessions = await roleSessions(work, role, byRole, claimed);
      if (what === "child") {
        if (!child || !sessionPattern.test(child))
          throw new Error("read child needs a harness session ID");
        const parents = await loggedOf(sessions, why);
        if (
          !parents.some((lines) =>
            lines?.some((line) => line.source === "child_end" && line.child === child)
          )
        )
          throw new Error(
            `there is no recorded completion of child ${child} for the ${role}${why.length ? `: ${why.join("; ")}` : ""}`
          );
        const [lines] = await loggedOf([child], why);
        if (!lines)
          throw new Error(
            `the harness does not hold child ${child}${why.length ? `: ${why.join("; ")}` : ""}`
          );
        return lines;
      }
      const names = sessions
        .filter((session) => /^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(session))
        .map((session) => `-name '${session}.jsonl'`);
      const paths = agents.map((key) => `-path './${key}/claude/projects/*.jsonl'`);
      const disk =
        pod && names.length > 0
          ? await filesOf(
              pod,
              `find . -type f \\( ${paths.join(" -o ")} \\) \\( ${names.join(" -o ")} \\)`
            ).catch((error) => {
              failures.push(`the pod's disk: ${error}`);
              return [];
            })
          : [];
      const stores: Store[] = [
        ...(pod
          ? [tryStore("the database of Oh My Pi", (rest) => storedOf(pod, rest), failures)]
          : []),
        tryStore("the central harness", (rest) => loggedOf(rest, why, failures), failures),
      ];
      const { lines, read, missing } = await conversationFrom(disk, sessions, stores);
      for (const reason of [...why, ...failures]) console.error(`agent-staging.ts: ${reason}`);
      for (const session of missing)
        console.error(
          `agent-staging.ts: the conversation of ${role} leaves out session ${session}`
        );
      if (read === 0) throw new Error(`no store holds the conversation of ${role}`);
      if (missing.length > 0 && failures.length > 0)
        throw new Error(`the conversation of ${role} is incomplete after a store failed`);
      return lines;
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

async function holderOf(issue: string, name: string, byRole: boolean): Promise<string | undefined> {
  const claims = await claimsOf("--issue", issue);
  return claimedBy(claims, issue, name, byRole)[0];
}

async function say(issue: string, text: string, role: string) {
  const work = await workOf(issue);
  const byRole = namesRole(work, role);
  const to =
    agentsIn(work, role)
      .map((agent) => sessionOf(work, agent, byRole ? role : undefined))
      .findLast((session) => session !== null) ?? (await holderOf(issue, role, byRole));
  if (!to || text === "") throw new Error(`there is no session of the ${role}, or no text for it`);
  await dispatch("comment", "--issue", issue, "--body", text, "--mention", `session:${to}`);
}

async function kill(issue: string, who: string, role: string): Promise<unknown> {
  const pod = await needPod(issue);
  const processes = await processesOf(pod, issue);
  let signal: PodSignal = "SIGKILL";
  let pids: number[] = [];
  if (who === "agent") {
    const work = await workOf(issue);
    const keys = agentsIn(work, role);
    const byRole = namesRole(work, role);
    if (!byRole) {
      const claims = claimsFor(await claimsOf("--issue", issue), issue, role, false);
      checkAgentRole(role, [...rolesOfAgent(work, role), ...claims.map((entry) => entry.role)]);
    }
    pids = programsIn(processes)
      .filter((each) => keys.includes(each.agent) && (!byRole || each.role === role))
      .flatMap((each) => each.pids);
  } else if (who === "envoy-agent") {
    pids = processes.filter(({ name }) => name === "envoy-agent").map(({ pid }) => pid);
    if (pids.length > 1)
      pids = processes
        .filter((each) => each.name === "envoy-agent" && each.role === role)
        .map(({ pid }) => pid);
  } else if (who === "launcher") {
    signal = "SIGABRT";
    pids = processes
      .filter(({ name, word }) => name === "legion" && word === "launcher")
      .map(({ pid }) => pid);
  } else throw new Error(`nobody is called ${who}`);
  if (pids.length === 0) throw new Error(`no ${who} runs`);
  await signalPod(pod, processes, pids, signal);
  return pids;
}

function orderOf(issue: string, words: string[], options: Record<string, string>): Order {
  const [door, action = "", ...rest] = words;
  const [, name, value] =
    /^(count|lose-answer|hold|late|refuse|delay(?=:[1-9])|status(?=:[45]\d\d$))(?::(\d+))?$/.exec(
      action
    ) ?? [];
  if (!doors.includes(door as Door) || !name || rest.length > 0)
    throw new Error(`no fault is called ${words.join(" ")}`);
  const { from, match, body, times = "0", instead = issue } = options;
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
  for (const pattern of [match, body]) if (pattern) new RegExp(pattern);
  return {
    owner: issue,
    issue: instead,
    door: door as Door,
    action: name as Action,
    value: Number(value ?? 0),
    from,
    match,
    body,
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
  if (argv[0] === "check-executor-registration" && argv.length === 1)
    return enrollmentEvidence("cannot check the executor registration database", async () => {
      // An impossible ID checks the exact read-only query without requiring a running executor.
      await executorRegistrations("", { uid: "", name: "" });
      return { executorRegistrationQuery: true };
    });
  const option = { type: "string" } as const;
  const { values, positionals } = parseArgs({
    args: argv,
    allowPositionals: true,
    options: {
      from: option,
      match: option,
      body: option,
      times: option,
      instead: option,
      lose: option,
      baseline: option,
    },
  });
  const [verb, issue, ...words] = positionals;
  if (!issue) throw new Error(usage);
  if (verb === "project") {
    const [order, ...roles] = words;
    if (issue === "backend") {
      if (Object.keys(values).length > 0 || ![0, 2].includes(words.length)) throw new Error(usage);
      await ask({ verb: "about", issue: nobody });
      if (words.length === 0) {
        const text = (await configOfDaemon()).data[configKey];
        return (Bun.YAML.parse(text) as Config).worker_backends ?? {};
      }
      const [role, program] = words;
      await writeConfig((text) => withBackend(text, role, program));
      return turnDaemon("restart");
    }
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
      if (words[0] && !doors.includes(words[0] as Door)) throw new Error(usage);
      await ask({ verb, issue, door: words[0] });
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
      if (
        words[0] === "enrollment-before" &&
        words.length === 2 &&
        Object.keys(values).length === 0
      )
        return enrollmentEvidence("cannot read the enrollment baseline", async () => {
          await ask({ verb: "about", issue });
          return enrollmentBaseline(issue, words[1]);
        });
      if (
        words[0] === "enrollment" &&
        words.length === 3 &&
        Object.keys(values).length === 1 &&
        values.baseline
      )
        return enrollmentEvidence("cannot read the current enrollment evidence", async () => {
          await ask({ verb: "about", issue });
          return readEnrollment(issue, words[1], words[2], values.baseline as string);
        });
      if (
        words[0] === "enrollment" ||
        words[0] === "enrollment-before" ||
        values.baseline !== undefined
      )
        throw new Error(usage);
      await ask({ verb: "about", issue });
      return readOf(issue, words[0] ?? "", words[1] ?? "implementer", words[2]);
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

  const auditFrom = Date.parse("2030-01-01T00:00:00Z");
  const auditNow = Date.parse("2030-01-01T00:10:00Z");
  const auditCentral = { uid: "central-pod", account: centralAccount };
  const auditClaim = "claim-for-test";
  const auditExecutor = {
    uid: "worker-pod",
    account: "system:serviceaccount:legion:worker",
    enrollment: "worker-E",
    registration: { id: `${auditClaim}/3`, incarnation: "current", registeredAt: (auditFrom + 3000) / 1000 },
  };
  const auditDaemon = daemonAccounts[0];
  const ready = {
    executorListen: "127.0.0.1:1234",
    enrollmentId: "E",
    leaseEnd: "2030-01-01T00:20:00Z",
  };
  const auditKeeper = [
    `2030-01-01T00:00:01Z {"msg":"cipherclient: the pod's enrollment is live","enrollment":"E"}`,
    `2030-01-01T00:05:00Z msg="cipherclient: the pod's enrollment was renewed" enrollment=E lease_expires_at=2030-01-01T00:15:00Z`,
    `2030-01-01T00:08:00Z {"msg":"cipherclient: the pod's enrollment was renewed","enrollment":"E","lease_expires_at":"2030-01-01T00:20:00Z"}`,
  ];
  const auditVerified = (identity: EnrollmentPod, verifier: string, enrollment: string) => ({
    message: enrollmentVerified,
    claim: auditClaim,
    verifier,
    service_account: identity.account,
    pod_uid: identity.uid,
    enrollment,
    at: auditFrom + 2000,
  });
  const auditBroker = [
    auditVerified(auditCentral, auditDaemon, "E"),
    auditVerified(auditExecutor, auditCentral.account, auditExecutor.enrollment),
  ];
  const admissionFields = {
    msg: "executor admitted",
    executor_id: auditExecutor.registration.id,
    incarnation: auditExecutor.registration.incarnation,
    enrollment_id: auditExecutor.enrollment,
    pod_uid: auditExecutor.uid,
    broker_epoch: auditFrom * 1000,
  };
  const admitted = (fields: Partial<typeof admissionFields> = {}, at = auditFrom + 4000) =>
    `${new Date(at).toISOString()} ${JSON.stringify({ ...admissionFields, ...fields })}`;
  const currentAdmission = admitted();
  const tried = (probe: () => unknown) => {
    try {
      return probe();
    } catch (error) {
      return (error as Error).message;
    }
  };
  const audit = (
    keeper: string[],
    logs: BrokerLog[],
    lease = ready,
    admissions = [currentAdmission],
    started = auditFrom
  ) => {
    const roles = rolesLogOf([...keeper, ...admissions].join("\n"), started);
    return tried(() => enrollmentFrom(
      auditClaim, logs, roles,
      { ...auditCentral, ...keeperEnrollment(roles, lease, auditNow) },
      auditExecutor, auditDaemon, auditFrom, auditNow));
  };
  const accepted = { enrollment: "E", renewals: 2, harnessPod: "central-pod", executorPod: "worker-pod" };
  const noAdmission = "UNKNOWN the roles log does not show one admission for the current executor registration";
  const wrongAdmission = "UNKNOWN the executor admission does not match the current enrollment and registration";
  const wrongVerification = "UNKNOWN the broker did not verify the admitted enrollment of this executor pod";
  same("no admission for the current executor", audit(auditKeeper, auditBroker, ready, []), noAdmission);
  same("the same pod and enrollment's earlier verification cannot replace a new admission",
    audit(auditKeeper, auditBroker, ready, [admitted({ incarnation: "earlier" })]), noAdmission);
  same("an admission for another generation",
    audit(auditKeeper, auditBroker, ready, [admitted({ executor_id: `${auditClaim}/2` })]), noAdmission);
  same("an admission for another enrollment",
    audit(auditKeeper, auditBroker, ready, [admitted({ enrollment_id: "old" })]), wrongAdmission);
  same("an admission for another pod",
    audit(auditKeeper, auditBroker, ready, [admitted({ pod_uid: "other" })]), wrongAdmission);
  same("an admission before the current registration",
    audit(auditKeeper, auditBroker, ready, [admitted({}, auditFrom + 2000)]), wrongAdmission);
  same("two admissions for the current incarnation",
    audit(auditKeeper, auditBroker, ready, [currentAdmission, admitted({ enrollment_id: "other" })]), noAdmission);
  const futureAdmission = admitted({}, auditNow + 1000);
  same("a future admission cannot certify a current registration",
    audit(auditKeeper, auditBroker, ready, [futureAdmission]), wrongAdmission);
  same("a future duplicate still makes the current admission ambiguous",
    audit(auditKeeper, auditBroker, ready, [currentAdmission, futureAdmission]), noAdmission);
  const started = auditFrom + 5000;
  const restartedKeeper = auditKeeper.map((line) => line.replace("T00:00:01Z", "T00:00:06Z"));
  const restartedBroker = [{ ...auditBroker[0], at: auditFrom + 7000 }, auditBroker[1]];
  same("the previous roles container's admission is outside the current log window",
    audit(restartedKeeper, restartedBroker, ready, [currentAdmission], started), noAdmission);
  same("only admissions inside the current roles container's window count",
    audit(restartedKeeper, [
      restartedBroker[0], { ...auditBroker[1], at: auditFrom + 7500 },
    ], ready, [currentAdmission, admitted({}, auditFrom + 8000)], started),
    accepted);
  same("a verification for another worker enrollment",
    audit(auditKeeper, [auditBroker[0], { ...auditBroker[1], enrollment: "old" }]), wrongVerification);
  same("a verification after admission cannot certify it",
    audit(auditKeeper, [auditBroker[0], { ...auditBroker[1], at: auditFrom + 5000 }]), wrongVerification);
  same("a current admission still requires a matching broker row",
    audit(auditKeeper, [auditBroker[0]]), wrongVerification);
  same("a single keeper renewal is insufficient", audit(auditKeeper.slice(0, 2), auditBroker),
    "UNKNOWN the keeper did not show two increasing renewals of its current enrollment");
  same("a repeated keeper lease is insufficient", audit([...auditKeeper.slice(0, 2), auditKeeper[1]], auditBroker),
    "UNKNOWN the keeper did not show two increasing renewals of its current enrollment");
  same("an expired ready lease is insufficient",
    audit(auditKeeper, auditBroker, { ...ready, leaseEnd: "2030-01-01T00:09:00Z" }),
    "UNKNOWN the keeper has no current unexpired ready lease");
  same("an unclassified broker warning cannot prove a refusal", audit(auditKeeper, [
    ...auditBroker,
    { claim: auditClaim, message: enrollmentRefused, at: auditNow, error: "private-proof-store-sentinel" },
  ]), "UNKNOWN the broker logged an unclassified enrollment proof error for this claim");
  same("an empty broker log is unknown", audit(auditKeeper, []), "UNKNOWN the broker log is empty");
  same("a verification from another executor pod", audit(auditKeeper, [auditBroker[0], { ...auditBroker[1], pod_uid: "other" }]),
    wrongVerification);
  same("a verification for another keeper enrollment", audit(auditKeeper, [{ ...auditBroker[0], enrollment: "other" }, auditBroker[1]]),
    "UNKNOWN the broker did not verify the current keeper enrollment of this harness pod");
  same("a broker verification before registration can match the exact post-commit admission",
    audit(auditKeeper, auditBroker), accepted);
  const textAdmission = [
    new Date(auditFrom + 4000).toISOString(),
    ...Object.entries(admissionFields).map(([name, value]) => `${name}=${JSON.stringify(value)}`),
  ].join(" ");
  same("a text handler can record the current admission",
    audit(auditKeeper, auditBroker, ready, [textAdmission]), accepted);
  const again = auditKeeper.map((line) => line.replace("the pod's enrollment is live", "the pod enrolled again")
    .replace('enrollment":"E"', 'enrollment":"new"').replace("enrollment=E", "enrollment=new"));
  same("re-enrollment after a historical enrollment", audit([auditKeeper[0], ...again],
    [{ ...auditBroker[0], enrollment: "new" }, auditBroker[1]], { ...ready, enrollmentId: "new" }),
    { ...accepted, enrollment: "new" });
  const brokerEnv = [
    { name: "BROKER_HARNESS_ENROLLMENT_VERIFIERS", value: [...daemonAccounts, centralAccount].join("\n") },
    { name: "BROKER_SERVICE_LOGINS", value: `legion-harness=${centralAccount}=dispatch-stg` },
  ];
  same("duplicate broker environment setting", tried(() => brokerSettings([...brokerEnv, brokerEnv[0]])),
    "BROKER_HARNESS_ENROLLMENT_VERIFIERS is declared more than once");
  same("unresolved broker environment setting", tried(() => brokerSettings([brokerEnv[0], {
    name: brokerEnv[1].name, valueFrom: { configMapKeyRef: { key: "setting" } },
  }])), "UNKNOWN BROKER_SERVICE_LOGINS does not have one literal value");
  same("conflicting service login", tried(() => brokerSettings([brokerEnv[0], {
    ...brokerEnv[1], value: `${brokerEnv[1].value} other=${centralAccount}=dispatch-stg`,
  }])), "the broker has conflicting enrollment verifier or service login settings");
  same("fixed broker settings compare without environment ordering",
    brokerSettings(brokerEnv.toReversed()), brokerSettings(brokerEnv));
  const rolesStatus: PodItem = {
    metadata: { name: "central", uid: auditCentral.uid },
    status: {
      phase: "Running",
      conditions: [{ type: "Ready", status: "True" }],
      containerStatuses: [{ name: "roles", ready: true, restartCount: 0,
        containerID: "containerd://roles", state: { running: { startedAt: "2030-01-01T00:00:00Z" } } }],
    },
  };
  same("a failed roles pod cannot supply a ready lease", tried(() => servingContainer({
    ...rolesStatus, status: { ...rolesStatus.status, phase: "Failed" },
  }, "roles")), "UNKNOWN the required container is not currently serving");
  same("current ready roles container", servingContainer(rolesStatus, "roles").containerID, "containerd://roles");
  const outcome = async (check: () => Promise<unknown>) => {
    try {
      await check();
      return [0, null];
    } catch (error) {
      return [exitFor(error), (error as Error).message];
    }
  };
  const route = new URL("https://broker.test");
  same("a broker transport error cannot print the command's diagnostic", await outcome(() =>
    enrollmentEvidence("cannot read the broker replica log", async () => {
      throw new Error("UNKNOWN private-broker-sentinel");
    })), [2, "UNKNOWN cannot read the broker replica log"]);
  same("an unreachable HTTP broker is unknown", await outcome(() => enrollmentRoute(route, async () => {
    throw new Error("private-http-sentinel");
  })), [2, "UNKNOWN cannot reach the broker enrollment route"]);
  same("a broker returning 503 is unknown", await outcome(() => enrollmentRoute(route, async () =>
    new Response(null, { status: 503 }))), [2, "UNKNOWN the broker enrollment route is unavailable"]);
  same("a throttled absent-route check is unknown", await outcome(() => enrollmentRoute(route, async () =>
    new Response(null, { status: 429 }))), [2, "UNKNOWN the broker enrollment route is unavailable"]);
  const post = (status: number) => async (url: URL) =>
    url.pathname === "/v1/harness-enrollments-absent"
      ? new Response(null, { status: 404 })
      : Response.json({ code: "ACCOUNT_TOKEN_INVALID" }, { status });
  same("a throttled enrollment request is unknown", await outcome(() => enrollmentRoute(route, post(429))),
    [2, "UNKNOWN the broker enrollment route is unavailable"]);
  same("an absent enrollment endpoint is unknown", await outcome(() => enrollmentRoute(route, post(404))),
    [2, "UNKNOWN the broker enrollment route is unavailable"]);
  same("an enrollment endpoint taking unauthenticated requests fails", await outcome(() => enrollmentRoute(route, post(200))),
    [1, "the enrollment route did not refuse an unauthenticated request as expected"]);
  same("the enrollment route refuses unauthenticated requests", await outcome(() => enrollmentRoute(route, post(401))),
    [0, null]);

  const modelMarker = "agent-restart-ready-42";
  same(
    "the model fault names the tool result that carried the marker",
    [
      requestToolCall(
        JSON.stringify({
          messages: [
            {
              role: "user",
              content: [
                { type: "tool_result", tool_use_id: "anthropic-call", content: modelMarker },
              ],
            },
          ],
        }),
        modelMarker
      ),
      requestToolCall(
        JSON.stringify({
          input: [{ type: "function_call_output", call_id: "responses-call", output: modelMarker }],
        }),
        modelMarker
      ),
      requestToolCall(
        JSON.stringify({
          messages: [{ role: "tool", tool_call_id: "chat-call", content: modelMarker }],
        }),
        modelMarker
      ),
      requestToolCall(
        JSON.stringify({ messages: [{ role: "user", content: modelMarker }] }),
        modelMarker
      ),
    ],
    ["anthropic-call", "responses-call", "chat-call", undefined]
  );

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
    [
      "central model request for the issue",
      order("model hold", { from: "daemon", body: "ready-42" }),
      seen({ door: "model", path: "/v1/responses", body: '{"text":"ready-42 T-1"}' }),
      true,
    ],
    [
      "central model request for another issue",
      order("model hold", { from: "daemon", body: "ready-42" }),
      seen({ door: "model", path: "/v1/responses", body: '{"text":"ready-42 T-12"}' }),
      false,
    ],
    [
      "model request from another issue's pod",
      order("model hold", { from: "daemon", body: "ready-42" }),
      seen({ door: "model", pod: "T-12", path: "/v1/responses", body: '{"text":"ready-42 T-1"}' }),
      false,
    ],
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
  ])
    try {
      order(words);
      same(`the fault ${words}`, "taken", "refused");
    } catch {}

  const upstream = http.createServer(async (request, response) => {
    let body = "";
    for await (const chunk of request) body += chunk;
    response.end(`${request.method} ${request.url} ${body}`);
  });
  const echo = net.createServer((socket) => socket.pipe(socket));
  const listening = async (server: net.Server) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    server.once("listening", resolve);
    if (!server.listening) await promise;
  };
  for (const server of [upstream, echo]) await listening(server.listen(0, "127.0.0.1"));
  const portOf = (server: net.Server) => (server.address() as net.AddressInfo).port;
  const to = (server: net.Server) => new URL(`http://127.0.0.1:${portOf(server)}`);
  let pods = new Map([["127.0.0.1", { name: "pod-1", issue: "T-1" }]]);
  const through = new PassThrough(
    [
      { door: "dispatch", listen: 0, upstream: to(upstream) },
      { door: "envoy", listen: 0, upstream: to(upstream) },
      { door: "daemon", listen: 0, upstream: to(echo) },
      { door: "store", listen: 0, upstream: to(echo) },
    ],
    async () => pods
  );
  const servers = through.listen();
  for (const server of servers) await listening(server);
  const [dispatchPort, envoyPort, daemonPort, storePort] = servers.map((server) => portOf(server));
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
  same("what was met", through.met("T-1"), [
    { door: "dispatch", action: "refuse", requests: 2, most: 0, same: 1 },
    { door: "dispatch", action: "count", requests: 4, most: 2, same: 3 },
  ]);
  through.off("T-2");
  same("the end of another issue's faults", through.met("T-1").length, 2);
  await turn(through, { verb: "off", issue: "T-1", door: "envoy", before: "127.0.0.1" });
  same("the end of the faults of another door", through.met("T-1").length, 2);
  through.off("T-1");
  same(
    "after the end",
    [await send(dispatchPort, "/no"), through.met("T-1")],
    ["200 POST /no ", []]
  );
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
  for (const server of [...servers, ...slowly, upstream, echo]) server.close();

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
  const stayIdentity = { pid: stays.pid, started: processStat(String(stays.pid), readFileSync).started };
  const stale = { pid: leaves.pid, started: "0" };
  const stoppedAt = (targets: SignalTarget[]) => Bun.spawn(
    ["bun", "-e", `(${sendSignals})(${JSON.stringify(targets)},"SIGSTOP",${processStat},2)`],
    { stderr: "ignore" },
  );
  same("a stale process refuses the whole stop", (await stoppedAt([stale, stayIdentity]).exited) !== 0, true);
  same("a stale process leaves the other running", await stopped(false), false);
  same("the observed process can be stopped", await stoppedAt([stayIdentity]).exited, 0);
  same("the observed process is stopped", await stopped(true), true);
  same("which goes on by itself", await stopped(false), false);
  stays.kill("SIGKILL");
  await stays.exited;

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
  // The executor of the Go harness runs its helpers, legion-toolreap for each generation of tools
  // and legion-toolwrap for each call; a helper whose parent is not the agent's is no program.
  const executor = { word: "executor", claude: false, agent: "task-2f" };
  const helper = { ...executor, word: "" };
  const onHarness = [
    tree(15, 1, "legion-harness", executor),
    tree(16, 1, "legion-toolreap", helper),
    tree(17, 16, "legion-toolwrap", helper),
    tree(18, 17, "bash", { ...helper, word: "-c" }),
  ];
  same(
    "the Go harness's executor is the program, not its helpers",
    programsIn(onHarness).map(({ program, pids }) => [program, pids]),
    [["legion-harness", [15]]]
  );
  same(
    "only a harness executor is an agent program",
    [
      programsIn([...onHarness, tree(20, 15, "omp", helper)]).map(({ program, pids }) => [
        program,
        pids,
      ]),
      programsIn([tree(15, 1, "legion-harness", { ...executor, word: "client" })]),
      programsIn([tree(16, 1, "legion-toolreap", helper), tree(17, 16, "envoy-agent", helper)]),
    ],
    [[["legion-harness", [15]]], [], []]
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
      "implementer",
      true
    ),
    { all: ["s1", "s3"], runs: true }
  );
  const ended = launched({ agent_key: "a", session: "s1", ended_at: "x" }, { agent_key: "a" });
  same("no agent of a task runs", sessionsOf(ended, "a", false), { all: ["s1"], runs: false });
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
      "task-1f",
      false
    ),
    ["s5"]
  );

  same("a conversation", conversationIn(files), [
    { at: 9.5, id: "1", kind: "message", name: "", text: "do it" },
    { at: 9.5, id: "3", kind: "answer", name: "", text: "I do." },
    { at: 9.5, id: "t", kind: "call", name: "Bash", text: '{"command":"ls"}' },
    { at: 9.5, id: "t", kind: "result", name: "Bash", text: "a" },
    { at: null, id: "5", kind: "message", name: "", text: "more" },
  ]);
  const event = (seq: number, kind: string, body: HarnessEvent["body"]): HarnessEvent => ({
    seq,
    kind,
    at: "2027-01-02T03:04:05.123456789Z",
    body,
  });
  const said = (role: string, content: HarnessItem["content"]) => ({
    type: "message",
    role,
    content,
  });
  const bashCall = (id: string, args: string) => ({
    type: "function_call",
    call_id: id,
    name: "bash",
    arguments: args,
  });
  const prompt = "Your turn ended, and your task is not done.";
  const logged = [
    event(1, "input", { items: [said("user", [{ text: "do it" }])] }),
    event(2, "turn_started", {}),
    event(3, "model_reply", {
      items: [
        { type: "reasoning" },
        said("assistant", [{ text: "I do." }]),
        bashCall("c1", '{"command": "ls"}'),
        bashCall("c2", "{"),
      ],
    }),
    event(4, "tool_result", {
      call_id: "c1",
      status: "ok",
      result: { content: [{ text: prompt }, { text: "b" }] },
    }),
    event(5, "input", { items: [said("developer", "more")] }),
  ];
  const loggedAt = Date.parse("2027-01-02T03:04:05.123Z") / 1000;
  same("a conversation of the Go harness", harnessLines(logged), [
    { at: loggedAt, id: "1", kind: "message", name: "", text: "do it" },
    { at: loggedAt, id: "3", kind: "answer", name: "", text: "I do." },
    { at: loggedAt, id: "c1", kind: "call", name: "bash", text: '{"command":"ls"}' },
    { at: loggedAt, id: "c2", kind: "call", name: "bash", text: '"{"' },
    { at: loggedAt, id: "c1", kind: "result", name: "bash", status: "ok", text: `${prompt}\nb` },
    { at: loggedAt, id: "5", kind: "message", name: "", text: "more" },
  ]);
  same("a durable start preserves its executor ID and incarnation separately",
    harnessLines([...logged.slice(0, 3), event(4, "tool_started", {
      call_id: "c1", executor_id: "executor-id", executor_incarnation: "executor-incarnation",
    })], "session").at(-1),
    { at: loggedAt, id: "c1", kind: "tool_started", name: "bash", text: null,
      session: "session", seq: 4, executor: "executor-id", executorIncarnation: "executor-incarnation" });
  const notStarted = "the tool did not run: its executor ended before it released the tool";
  const failures = [
    { status: "not_started", result: { isError: true, content: [{ text: notStarted }] } },
    { status: "ok", result: { isError: true, content: [{ text: "error" }] } },
    { status: "ok", exit_code: 1, result: { content: [{ text: "failed" }] } },
  ];
  same(
    "failed Go tool results have no successful output",
    failures.map((body) =>
      harnessLines([event(1, "tool_result", { call_id: "c1", ...body })]).map(
        ({ text, status, diagnostic, exitCode }) => [text, status, diagnostic, exitCode]
      )
    ),
    [[[null, "not_started", notStarted, undefined]], [[null, "error", "error", undefined]],
      [[null, "error", "failed", 1]]]
  );
  const froms: number[] = [];
  const pages: Record<number, HarnessPage> = {
    1: { events: logged.slice(0, 2), next: 3 },
    3: { events: logged.slice(2), next: 0 },
  };
  const history = await historyOf(async (from) => {
    froms.push(from);
    return pages[from];
  });
  same(
    "every page of a history",
    [froms, history.map(({ seq }) => seq)],
    [
      [1, 3],
      [1, 2, 3, 4, 5],
    ]
  );
  const back = await historyOf(async () => ({ events: [], next: 1 })).then(
    () => "taken",
    () => "refused"
  );
  same("a history that names a page again", back, "refused");
  const printedPage = (result: unknown) =>
    [
      '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}',
      JSON.stringify({ jsonrpc: "2.0", id: 2, result }),
      "",
    ].join("\n");
  same("the history response", pageIn({ out: printedPage(pages[1]), err: "", code: 0 }), pages[1]);
  const pageOf = (out: string, code = 0, err = "") => {
    try {
      return pageIn({ out, err, code });
    } catch {
      return "refused";
    }
  };
  same(
    "a client that printed no page",
    [
      pageOf(printedPage({ events: [] })),
      pageOf(printedPage({ events: [], next: -1 })),
      pageOf(""),
      pageOf(JSON.stringify(pages[3])),
      pageOf(printedPage(pages[1]), 1),
    ],
    ["refused", "refused", "refused", "refused", "refused"]
  );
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

  const refused = (what: string, act: () => unknown, diagnostic?: string) => {
    let got = "taken";
    try {
      act();
    } catch (error) {
      got = diagnostic ? (error instanceof Error ? error.message : String(error)) : "refused";
    }
    same(what, got, diagnostic ?? "refused");
  };
  const shim = { word: "worker-shim" };
  const relay = { word: `/opt/x${adapter}` };
  const other = { agent: "architect", role: "architect", claude: false };
  const older = [tree(5, 1, "legion", shim), tree(6, 5, "sh"), tree(7, 6, "claude")];
  const newer = [tree(8, 1, "legion"), tree(9, 8, "node", relay), tree(10, 9, "claude")];
  same(
    "how each agent was started",
    startedIn([
      ...older,
      tree(11, 7, "claude"),
      ...newer,
      tree(12, 1, "legion", { ...shim, ...other }),
      tree(13, 12, "omp", other),
      tree(14, 1, "legion", { ...shim, agent: "tester" }),
      ...onHarness,
      tree(19, 1, "legion-harness", { ...executor, word: "roles", agent: "tester" }),
    ]).map(({ agent, way, claude, harness, pids }) => [agent, way, claude, harness, pids]),
    [
      ["task-1f", "v1", true, false, [7]],
      ["task-1f", "v2", true, false, [9, 10]],
      ["architect", "v1", false, false, [13]],
      ["task-2f", "v2", false, true, [15]],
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
  const architect = claim("legion-t-t-1-architect", "architect");
  const bare = { ...tree(15, 1, "legion-harness", { word: "executor" }), claim: architect.token, started: "100" };
  const snap = (unreadable: boolean, reused: boolean) => {
    let reads = 0;
    const fs = {
      readdirSync: () => unreadable ? ["15", "16"] : ["15"],
      readFileSync: (path: string) => {
        if (path !== "/proc/15/cmdline")
          throw Object.assign(new Error("cannot read process file"), { code: "EACCES" });
        return ["legion-harness", "executor", "--harness-address=x", `--claim=${architect.token}`,
          "--generation=3"].join("\0");
      },
    };
    const stat = () => ({ state: "S", parent: 1, name: "legion-harness",
      started: reused && reads++ > 0 ? "101" : "100" });
    return processesIn(JSON.stringify(listProcesses(stat, argument, fs)));
  };
  same("the architect's claim supplies its session without any workflow launch",
    agentsInPod(snap(false, false), "u", "T-1", { attempts: [] }, [architect])
      .map(({ role, conversation }) => [role, conversation]), [["architect", "s"]]);
  refused("an unreadable second executor is ambiguous",
    () => bindProcesses(snap(true, false), "u", "T-1", [architect]), "cannot identify process 16 in the pod");
  refused("a reused PID is ambiguous",
    () => bindProcesses(snap(false, true), "u", "T-1", [architect]), "cannot identify process 15 in the pod");
  refused("duplicate executor processes are ambiguous",
    () => bindProcesses([bare, { ...bare, pid: 16 }], "u", "T-1", [architect]));
  // The harness answers a session that it does not hold with session_not_found; another refusal,
  // or a session that goes away between pages, is an error.
  const refusal = (code: string, id = 2) =>
    JSON.stringify({ jsonrpc: "2.0", id, error: { code: -32002, data: { code } } });
  const absent = refusal("session_not_found");
  const forbidden = refusal("forbidden");
  same("a session that the harness does not hold", pageOf(absent, 1), null);
  same(
    "a different error with the missing-session data code",
    pageOf(absent.replace("-32002", "-32603"), 1),
    "refused"
  );
  same("a malformed history event", pageOf(printedPage({ events: [null], next: 0 })), "refused");
  same("history failure prints only a safe exit code",
    tried(() => pageIn({ code: 7, out: "", err: "private-history-sentinel" })),
    "the harness did not answer the reading of the history (exit 7)");
  const unrelatedPage = JSON.stringify({ jsonrpc: "2.0", id: 8, result: pages[1] });
  same(
    "only the requested response can give history or absence",
    [
      pageOf(`${unrelatedPage}\n${forbidden}`, 1),
      pageOf(`${refusal("session_not_found", 8)}\n${forbidden}`, 1),
      pageOf(forbidden, 1, absent),
      pageOf(absent, 0),
    ],
    ["refused", "refused", "refused", "refused"]
  );
  const missingHistory = await historyOf(async () => null);
  const lost = await historyOf(async (from) => (from === 1 ? pages[1] : null)).then(
    () => "taken",
    () => "refused"
  );
  same(
    "a history of no session, and one that goes away",
    [missingHistory, lost],
    [null, "refused"]
  );

  const harnessBin = mkdtempSync(join(tmpdir(), "agent-staging-harness-"));
  const program = (name: string, text: string) => {
    writeFileSync(join(harnessBin, name), `#!/bin/sh\n${text}\n`, { mode: 0o755 });
    return join(harnessBin, name);
  };
  const fakeHarness = program(
    harnessProgram,
    '[ "$1" != client ] || exec sh -c "$4"\nprintf "%s\\n" "$@"'
  );
  const named = (bin: string) => ({
    LEGION_HARNESS_BIN: bin,
    LEGION_HARNESS_DSN_FILE: "/run/it's the dsn",
    LEGION_HARNESS_MODELS_FILE: "/run/models.yaml",
    LEGION_HARNESS_AGENTS_DIR: "/run/agents",
  });
  const printedByGateway = await run([...(gatewayOf(named(fakeHarness)) ?? []), "x/y {}"]);
  same(
    "the gateway that reads the harness's log, through the shell",
    printedByGateway.split("\n"),
    [
      ...["gateway", "--stdio", "--stdio-actor", `person:${harnessReader}`],
      ...["--operator", harnessReader, "--postgres-dsn-file", "/run/it's the dsn"],
      ...["--models-file", "/run/models.yaml", "--agents-dir", "/run/agents", ""],
    ]
  );
  const oldSession = "11111111-1111-4111-8111-111111111111";
  const newSession = "22222222-2222-4222-8222-222222222222";
  const otherSession = "33333333-3333-4333-8333-333333333333";
  const answering = (code: string) => program(code, `
    [ "$#" -eq 5 ] && [ "$1" = client ] && [ "$2" = --legion ] && [ "$3" = --agent ] &&
      [ "$5" = '_dev.theorem.legion/history {"sessionId":"${newSession}","from":1,"to":${Number.MAX_SAFE_INTEGER}}' ] ||
      exit 64
    echo '${refusal(code)}'
    exit 1`);
  const readBy = async (bin: string) => {
    const history = historyReader(named(bin));
    return history ? history(newSession).catch(() => "refused") : "no reader";
  };
  same(
    "what the harness's client says when it ends with 1",
    [await readBy(answering("session_not_found")), await readBy(answering("forbidden"))],
    [null, "refused"]
  );
  rmSync(harnessBin, { recursive: true });
  same("no harness is named", historyReader({}), null);
  refused("a harness named in part", () => gatewayOf({ LEGION_HARNESS_BIN: fakeHarness }));

  // A role that moved from Claude Code to the Go harness: its old session is on the disk, its new
  // one in the central harness, and each store is asked only for the role's sessions that the stores
  // before it do not hold. A session of another role is never asked for or read.
  const storesAsked: string[][] = [];
  const heldBy =
    (held: Record<string, Line[]>): Store =>
    async (sessions) => {
      storesAsked.push(sessions);
      return sessions.map((session) => held[session] ?? null);
    };
  const oldTalk = JSON.stringify({
    uuid: "u1",
    type: "user",
    timestamp: "2027-01-02T03:00:00Z",
    message: { content: "the old task" },
  });
  const oldDisk: [string, string][] = [
    [`./task-1f/claude/projects/p/${oldSession}.jsonl`, oldTalk],
    [
      `./task-1f/claude/projects/p/${otherSession}.jsonl`,
      oldTalk.replace("u1", "u2").replace("the old task", "another role"),
    ],
  ];
  const otherLine: Line = { at: 1, id: "x", kind: "message", name: "", text: "another role" };
  const harnessHeld = heldBy({ [newSession]: harnessLines(logged), [otherSession]: [otherLine] });
  const movedRole = await conversationFrom(
    oldDisk,
    [oldSession, newSession],
    [heldBy({}), harnessHeld]
  );
  same(
    "a role that moved to the Go harness is read on both, and only its own sessions",
    [movedRole.lines.map(({ text }) => text), movedRole.missing, storesAsked],
    [
      ["the old task", "do it", "I do.", '{"command":"ls"}', '"{"', `${prompt}\nb`, "more"],
      [],
      [[newSession], [newSession]],
    ]
  );
  const laterDisk = oldTalk
    .replace("u1", "u3")
    .replace("03:00:00", "03:10:00")
    .replace("the old task", "the later task");
  const interleaved = await conversationFrom(
    [[`./task-1f/claude/projects/p/${otherSession}.jsonl`, laterDisk], oldDisk[0]],
    [oldSession, newSession, otherSession],
    [harnessHeld]
  );
  same(
    "interleaved disk and harness sessions keep their times",
    interleaved.lines.map(({ text }) => text),
    [
      "the old task",
      "do it",
      "I do.",
      '{"command":"ls"}',
      '"{"',
      `${prompt}\nb`,
      "more",
      "the later task",
    ]
  );
  const errors: string[] = [];
  const unreachable = tryStore(
    "Oh My Pi database",
    async () => {
      throw new Error("ECONNREFUSED");
    },
    errors
  );
  const recovered = await conversationFrom([], [newSession], [unreachable, harnessHeld]);
  same(
    "a database failure leaves the harness readable",
    [recovered.read, recovered.missing, errors],
    [1, [], ["Oh My Pi database: Error: ECONNREFUSED"]]
  );
  const leftOut = await conversationFrom(oldDisk, [oldSession, newSession], [heldBy({})]);
  same(
    "a session that no store holds is named",
    [leftOut.missing, leftOut.read],
    [[newSession], 1]
  );
  const none = await conversationFrom([], [newSession], [heldBy({}), heldBy({})]);
  same("and nothing read", [none.missing, none.read], [[newSession], 0]);

  // An explicit key must have one role across Dispatch and the daemon's claims.
  const down = () => Promise.reject(new Error("the daemon is down"));
  const endedWork = launched({ agent_key: "a", session: oldSession, ended_at: "x" });
  let claimsAsked = 0;
  const claimsUp = async () => {
    claimsAsked += 1;
    return [newSession];
  };
  const activeWork = launched({ agent_key: "a", session: oldSession, ended_at: null });
  const keyRead = (name: string, get: () => Promise<string[]>) =>
    roleSessions(activeWork, name, false, get).catch((error: Error) => error.message);
  same(
    "the sessions of a role while the daemon is down and up",
    [
      await roleSessions(endedWork, "implementer", true, down),
      await keyRead("a", down),
      await keyRead("unknown", down),
      await roleSessions(endedWork, "a", false, claimsUp),
      await roleSessions(endedWork, "b", false, claimsUp),
      await keyRead("a", claimsUp),
      await keyRead("a", async () => {
        checkAgentRole("a", ["implementer", "tester"]);
        return [otherSession];
      }),
      claimsAsked,
    ],
    [[oldSession], "cannot verify the role of agent key a; name the role",
      "cannot verify the role of agent key unknown; name the role", [oldSession, newSession],
      [newSession], [oldSession], "agent key a belongs to several roles, so name the role", 3]
  );
  const sharedWork: Workflow = {
    attempts: [
      ...endedWork.attempts,
      { definition: { role: "reviewer" }, launches: [{ agent_key: "a", session: otherSession }] },
    ],
  };
  const sharedClaims = [
    claim("legion-t-t-1-implementer", "reviewer", { session: otherSession }),
    claim("legion-t-t-1-a", "implementer", { session: newSession }),
  ];
  same(
    "shared agent keys cannot expand a role's sessions",
    [
      await roleSessions(sharedWork, "implementer", true, async () =>
        claimedBy(sharedClaims, "T-1", "implementer", true)
      ),
      await roleSessions(sharedWork, "a", false, down).then(
        () => "read",
        (error) => error.message
      ),
    ],
    [[oldSession, newSession], "agent key a belongs to several roles, so name the role"]
  );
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
  refused("a legacy program of another pod", () => startsIn("other", "T-1", claims, startedIn(older)));
  same("a slot can contain its issue key", slotOf(claim("legion-t-t-1-dev-t-1-suffix", "implementer"), "T-1"),
    "dev-t-1-suffix");
  const goStart = startedIn(older).map((program) => ({ ...program, harness: true }));
  same(
    "the Go claim belongs to the pod that ran its executor",
    startsIn("u", "T-1", claims, goStart).length,
    1
  );
  refused("an executor observed in a different pod does not count", () =>
    startsIn("old", "T-1", claims, goStart)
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
  same("a Codex role candidate reaches validation", withRoles(given, ["architect"]),
    given.replace("[implementer]", "[architect]"));
  const asked = ["architect", "implementer", "planner", "tester"];
  same("the roles that cannot move", immovable(given, asked), ["architect"]);
  same("no program is named", immovable("a: 1\n", asked), []);
  same(
    "a null backend map uses the default program",
    immovable("worker_backends: null\n", asked),
    []
  );
  same(
    "removing roles works with a null backend map",
    withRoles("acp_roles: [implementer]\nworker_backends: null\n", []),
    "acp_roles: []\nworker_backends: null\n"
  );
  const commented = given.replace("]", "] # by hand");
  same("a comment is lost", withRoles(withRoles(commented, []), ["implementer"]), given);
  const setting = "harness:\n  issuer: https://issuer.test\n  service_account: legion/harness\n";
  const onLegion = given.replace("implementer: claude", "implementer: legion") + setting;
  same("removing a legion role passes the candidate to validation", withRoles(onLegion, []),
    onLegion.replace("[implementer]", "[]"));
  same("a role on legion that stays", withRoles(onLegion, ["implementer"]), onLegion);
  same(
    "while another comes in",
    withRoles(onLegion, ["implementer", "planner"]),
    onLegion.replace("[implementer]", "[implementer, planner]")
  );
  same("is still no role that moves", immovable(onLegion, ["implementer"]), ["implementer"]);
  same(
    "the backend that is changed",
    withBackend(given + setting, "implementer", "legion"),
    onLegion
  );
  same("and put back", withBackend(onLegion, "implementer", "claude"), given + setting);
  const onOmp = given.replace("implementer: claude", "implementer: omp");
  same("an acp role on Oh My Pi", withBackend(given, "implementer", "omp"), onOmp);
  same("a legion backend candidate keeps the other settings", withBackend(given, "implementer", "legion"),
    given.replace("implementer: claude", "implementer: legion"));
  refused(
    "a role with no line of its own",
    () => withBackend(given, "tester", "omp"),
    "worker_backends in legion.yaml has no line of its own for tester; only such a line is changed"
  );
  refused("duplicate roles", () => withRoles(given, ["implementer", "implementer"]));
  same("role names are checked by the daemon", withRoles(given, ["typo"]), given.replace("[implementer]", "[typo]"));
  same("backend names are checked by the daemon", withBackend(taken, "implementer", "typo"),
    taken.replace("implementer: claude", "implementer: typo"));
  const spaced = given.replace("implementer: claude", "implementer:  claude");
  same(
    "an edit keeps the padding before the backend",
    withBackend(withBackend(spaced, "implementer", "omp"), "implementer", "claude"),
    spaced
  );
  same(
    "project backend refuses stray flags before checking the deployment",
    await call(["project", "backend", "--from", "daemon"]).then(
      () => false,
      (error) => error.message === usage
    ),
    true
  );
  same("a compatible ACP role can select Codex", withBackend(given, "implementer", "codex"),
    given.replace("implementer: claude", "implementer: codex"));
  refused("a program that is no name", () => withBackend(given, "implementer", "a b"));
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
  const asRoles = (roles: string[]) => (text: string) => withRoles(text, roles);
  same("the write of the owner", changed(map(...owners), asRoles([])), {
    manager: "z",
    map: { metadata: { name: "c" }, data: { [configKey]: taken, other: "x" } },
  });
  refused("a setting without an owner", () => changed(map(owners[0]), asRoles([])));
  refused("a setting with two", () => changed(map(...owners, field("w", "Apply")), asRoles([])));
  if (faults > 0) process.exit(1);
  console.log("ok self-test");
  process.exit(0);
}

function exitFor(error: unknown) {
  return error instanceof EnrollmentRejected ? 1 : error instanceof NothingEnded ? 3 : 2;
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
  process.exit(exitFor(error));
}
